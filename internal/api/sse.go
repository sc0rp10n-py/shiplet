package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// ---------------------------------------------------------------- change hub

// hub polls the database version once for all /events connections. The poller
// runs only while somebody listens.
type hub struct {
	store    *store.Store
	interval time.Duration
	log      *slog.Logger

	mu     sync.Mutex
	subs   map[chan struct{}]struct{}
	cancel context.CancelFunc
	closed bool
}

func newHub(s *store.Store, interval time.Duration, log *slog.Logger) *hub {
	return &hub{store: s, interval: interval, log: log, subs: map[chan struct{}]struct{}{}}
}

// subscribe returns a channel that receives (without blocking the poller) when
// the database changed, and a function to stop listening.
func (h *hub) subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		close(ch)
		return ch, func() {}
	}
	h.subs[ch] = struct{}{}
	if len(h.subs) == 1 {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel = cancel
		go h.poll(ctx)
	}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs, ch)
		if len(h.subs) == 0 && h.cancel != nil {
			h.cancel()
			h.cancel = nil
		}
	}
}

func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
	for ch := range h.subs {
		close(ch)
		delete(h.subs, ch)
	}
}

func (h *hub) poll(ctx context.Context) {
	last, err := h.store.DataVersion(ctx)
	if err != nil && ctx.Err() == nil {
		h.log.Warn("events: read data version", "err", err)
	}
	t := time.NewTicker(h.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		v, err := h.store.DataVersion(ctx)
		if err != nil {
			if ctx.Err() == nil {
				h.log.Warn("events: read data version", "err", err)
			}
			continue
		}
		if v == last {
			continue
		}
		last = v
		h.mu.Lock()
		for ch := range h.subs {
			select {
			case ch <- struct{}{}:
			default: // one change is already waiting
			}
		}
		h.mu.Unlock()
	}
}

// ---------------------------------------------------------------- stream plumbing

// sseStream is one open event stream.
type sseStream struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	timeout time.Duration
}

// openStream takes a stream slot and sends the headers. It answers the
// request and returns nil when there is no slot or no streaming support.
func (a *API) openStream(w http.ResponseWriter) (*sseStream, func()) {
	select {
	case a.streams <- struct{}{}:
	default:
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "too many open live views, close one and try again")
		return nil, nil
	}
	release := func() { <-a.streams }
	s := &sseStream{w: w, rc: http.NewResponseController(w), timeout: a.o.WriteTimeout}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := s.send(": connected\n\n"); err != nil {
		release()
		return nil, nil
	}
	return s, release
}

// send writes one chunk and flushes it, with a fresh write deadline so a
// long-lived stream survives the server's normal write timeout.
func (s *sseStream) send(chunk string) error {
	_ = s.rc.SetWriteDeadline(time.Now().Add(s.timeout)) // not every writer supports it
	if _, err := io.WriteString(s.w, chunk); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *sseStream) event(name, id string, data any) error {
	body, err := json.Marshal(data)
	if err != nil {
		return err
	}
	var b strings.Builder
	if id != "" {
		b.WriteString("id: " + id + "\n")
	}
	b.WriteString("event: " + name + "\ndata: ")
	b.Write(body) // JSON never contains a raw newline
	b.WriteString("\n\n")
	return s.send(b.String())
}

// ---------------------------------------------------------------- /events

func (a *API) events(w http.ResponseWriter, r *http.Request) {
	s, release := a.openStream(w)
	if s == nil {
		return
	}
	defer release()
	ch, unsub := a.hub.subscribe()
	defer unsub()
	beat := time.NewTicker(a.o.Heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-a.done:
			return
		case _, ok := <-ch:
			if !ok {
				return
			}
			// SSE needs a data line for the browser to dispatch the event.
			if s.send("event: change\ndata: {}\n\n") != nil {
				return
			}
		case <-beat.C:
			if s.send(": ping\n\n") != nil {
				return
			}
		}
	}
}

// ---------------------------------------------------------------- UTF-8

// splitComplete returns the longest prefix of b that does not end in the
// middle of a UTF-8 character, and the rest. Invalid bytes are not held back:
// only a real prefix of a longer character is.
func splitComplete(b []byte) (head, tail []byte) {
	for back := 1; back <= utf8.UTFMax-1 && back <= len(b); back++ {
		c := b[len(b)-back]
		if utf8.RuneStart(c) {
			if !utf8.FullRune(b[len(b)-back:]) {
				return b[:len(b)-back], b[len(b)-back:]
			}
			break
		}
	}
	return b, nil
}

// ---------------------------------------------------------------- deployment log

type logChunk struct {
	Offset int64  `json:"offset"`
	Text   string `json:"text"`
}

const logReadSize = 32 << 10

func (a *API) deploymentLog(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	if _, err := a.o.Store.GetDeployment(r.Context(), id); err != nil {
		a.storeError(w, r, err)
		return
	}
	offset := parseOffset(r.Header.Get("Last-Event-ID"))
	s, release := a.openStream(w)
	if s == nil {
		return
	}
	defer release()
	a.tailLog(r.Context(), s, id, offset)
}

func parseOffset(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// tailLog sends the log from offset until the deployment is final and the
// whole file was sent.
func (a *API) tailLog(ctx context.Context, s *sseStream, id, offset int64) {
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	var pending []byte // an incomplete character, carried to the next read
	buf := make([]byte, logReadSize)
	tick := time.NewTicker(a.o.LogPollInterval)
	defer tick.Stop()
	beat := time.NewTicker(a.o.Heartbeat)
	defer beat.Stop()

	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-a.done:
				return
			case <-beat.C:
				if s.send(": ping\n\n") != nil {
					return
				}
				continue
			case <-tick.C:
			}
		}
		// Read the status first. If it is final, everything the worker wrote
		// is already in the file, so one more drain gets the last line.
		d, err := a.o.Store.GetDeployment(ctx, id)
		if err != nil {
			if ctx.Err() == nil {
				a.log.Error("deployment log: read deployment", "id", id, "err", err)
			}
			return
		}
		if f == nil {
			if f, err = os.Open(rollout.LogPath(a.o.LogDir, id)); err != nil {
				f = nil
				if !errors.Is(err, os.ErrNotExist) {
					a.log.Error("deployment log: open", "id", id, "err", err)
					return
				}
			}
		}
		final := d.Status.Done()
		for f != nil {
			n, err := f.ReadAt(buf, offset+int64(len(pending)))
			if n == 0 && err != nil {
				break
			}
			chunk := append(pending, buf[:n]...)
			head, tail := splitComplete(chunk)
			pending = append([]byte(nil), tail...)
			if len(head) == 0 {
				continue
			}
			offset += int64(len(head))
			if s.event("log", strconv.FormatInt(offset, 10), logChunk{Offset: offset, Text: string(head)}) != nil {
				return
			}
		}
		if !final {
			continue
		}
		if len(pending) > 0 { // the file ends inside a character
			offset += int64(len(pending))
			if s.event("log", strconv.FormatInt(offset, 10), logChunk{Offset: offset, Text: string(pending)}) != nil {
				return
			}
		}
		view, err := a.deploymentView(ctx, d)
		if err != nil {
			a.log.Error("deployment log: final view", "id", id, "err", err)
			return
		}
		_ = s.event("done", "", view)
		return
	}
}

// ---------------------------------------------------------------- service logs

type liveLog struct {
	Text string `json:"text"`
}

func (a *API) serviceLogs(w http.ResponseWriter, r *http.Request) {
	_, env, svc, ok := a.serviceOf(w, r)
	if !ok {
		return
	}
	// The log stream must end when the client leaves or the API closes.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-a.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	rc, err := a.o.Worker.Logs(ctx, env.ID, svc.ID)
	if err != nil {
		a.log.Info("service logs unavailable", "env", env.ID, "service", svc.ID, "err", err)
		writeError(w, http.StatusConflict, "logs are not available: the service is not running, or the worker is offline")
		return
	}
	stop := context.AfterFunc(ctx, func() { rc.Close() })
	defer func() { stop(); rc.Close() }()

	s, release := a.openStream(w)
	if s == nil {
		return
	}
	defer release()

	chunks := make(chan []byte)
	go func() {
		defer close(chunks)
		buf := make([]byte, 8<<10)
		for {
			n, err := rc.Read(buf)
			if n > 0 {
				select {
				case chunks <- append([]byte(nil), buf[:n]...):
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	beat := time.NewTicker(a.o.Heartbeat)
	defer beat.Stop()
	var pending []byte
	for {
		select {
		case <-ctx.Done():
			return
		case <-beat.C:
			if s.send(": ping\n\n") != nil {
				return
			}
		case c, ok := <-chunks:
			if !ok {
				if len(pending) > 0 {
					_ = s.event("log", "", liveLog{Text: string(pending)})
				}
				_ = s.event("end", "", struct{}{})
				return
			}
			head, tail := splitComplete(append(pending, c...))
			pending = append([]byte(nil), tail...)
			if len(head) > 0 && s.event("log", "", liveLog{Text: string(head)}) != nil {
				return
			}
		}
	}
}

// ---------------------------------------------------------------- job run log

func (a *API) jobRunLog(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	f, err := os.Open(rollout.JobLogPath(a.o.LogDir, id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			notFound(w)
			return
		}
		a.serverError(w, r, fmt.Errorf("open job log %d: %w", id, err))
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		notFound(w)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", st.ModTime(), f)
}
