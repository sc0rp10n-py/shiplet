package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
)

type sseEvent struct {
	Name, ID, Data string
	Comment        string
}

type sseClient struct {
	t      *testing.T
	cancel context.CancelFunc
	resp   *http.Response
	events chan sseEvent
	closed chan struct{}
}

func (e *env) stream(path string, header map[string]string) *sseClient {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		e.t.Fatal(err)
	}
	c := &sseClient{t: e.t, cancel: cancel, resp: resp, events: make(chan sseEvent, 1000), closed: make(chan struct{})}
	e.t.Cleanup(c.close)
	if resp.StatusCode != 200 {
		return c
	}
	go func() {
		defer close(c.closed)
		defer close(c.events)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var cur sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if cur.Name != "" || cur.Data != "" {
					c.events <- cur
				}
				cur = sseEvent{}
			case strings.HasPrefix(line, ":"):
				c.events <- sseEvent{Comment: line}
			case strings.HasPrefix(line, "id: "):
				cur.ID = line[4:]
			case strings.HasPrefix(line, "event: "):
				cur.Name = line[7:]
			case strings.HasPrefix(line, "data: "):
				cur.Data += line[6:]
			}
		}
	}()
	return c
}

func (c *sseClient) close() { c.cancel(); c.resp.Body.Close() }

// next returns the next event that is not a comment.
func (c *sseClient) next() sseEvent {
	c.t.Helper()
	for {
		select {
		case ev, ok := <-c.events:
			if !ok {
				c.t.Fatal("stream ended")
			}
			if ev.Comment == "" {
				return ev
			}
		case <-time.After(5 * time.Second):
			c.t.Fatal("timed out waiting for an event")
		}
	}
}

func (c *sseClient) comment() string {
	c.t.Helper()
	for {
		select {
		case ev, ok := <-c.events:
			if !ok {
				c.t.Fatal("stream ended")
			}
			if ev.Comment != "" && ev.Comment != ": connected" {
				return ev.Comment
			}
		case <-time.After(5 * time.Second):
			c.t.Fatal("timed out waiting for a comment")
		}
	}
}

func (c *sseClient) ended() bool {
	select {
	case <-c.closed:
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

func (c *sseClient) quiet(d time.Duration) bool {
	select {
	case ev := <-c.events:
		return ev.Comment != "" // heartbeats do not count
	case <-time.After(d):
		return true
	}
}

type chunk struct {
	Offset int64  `json:"offset"`
	Text   string `json:"text"`
}

func (c *sseClient) chunk() chunk {
	c.t.Helper()
	ev := c.next()
	if ev.Name != "log" {
		c.t.Fatalf("event %q (%s), want log", ev.Name, ev.Data)
	}
	var ch chunk
	if err := json.Unmarshal([]byte(ev.Data), &ch); err != nil {
		c.t.Fatal(err)
	}
	if ev.ID != itoa(ch.Offset) {
		c.t.Fatalf("id %q does not match offset %d", ev.ID, ch.Offset)
	}
	return ch
}

func appendFile(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
}

func TestDeploymentLogStream(t *testing.T) {
	e := newEnv(t)
	v := e.project("lg", false, webSvc("web"))
	var d deploymentView
	e.ok(201, "POST", depPath("lg", "prod"), nil, &d)
	path := rollout.LogPath(e.logDir, d.ID)
	url := "/api/deployments/" + itoa(d.ID) + "/log"

	// The file does not exist yet: the stream waits.
	c := e.stream(url, nil)
	if !c.quiet(100 * time.Millisecond) {
		t.Fatal("event before any log")
	}
	appendFile(t, path, []byte("hello\n"))
	if ch := c.chunk(); ch.Text != "hello\n" || ch.Offset != 6 {
		t.Fatalf("%+v", ch)
	}
	// A character split across two writes is sent whole, later.
	ö := []byte("ö") // 2 bytes
	appendFile(t, path, append([]byte("w"), ö[0]))
	if ch := c.chunk(); ch.Text != "w" || ch.Offset != 7 {
		t.Fatalf("partial character leaked: %+v", ch)
	}
	appendFile(t, path, append([]byte{ö[1]}, "rld\n"...))
	if ch := c.chunk(); ch.Text != "örld\n" || ch.Offset != 13 {
		t.Fatalf("%+v", ch)
	}

	// Resume from an offset.
	r := e.stream(url, map[string]string{"Last-Event-ID": "6"})
	if ch := r.chunk(); ch.Text != "wörld\n" || ch.Offset != 13 {
		t.Fatalf("resume: %+v", ch)
	}

	// The final status is noticed, after the last line.
	appendFile(t, path, []byte("last line\n"))
	e.store.SetDeploymentStatus(context.Background(), d.ID, core.DeployFailed, "boom")
	if ch := c.chunk(); ch.Text != "last line\n" || ch.Offset != 23 {
		t.Fatalf("%+v", ch)
	}
	done := c.next()
	var dv deploymentView
	if done.Name != "done" || json.Unmarshal([]byte(done.Data), &dv) != nil || dv.ID != d.ID || dv.Status != core.DeployFailed || dv.Error != "boom" {
		t.Fatalf("done: %+v", done)
	}
	if !c.ended() {
		t.Fatal("stream did not end after done")
	}
	// Resuming a finished deployment at the end sends only done.
	f := e.stream(url, map[string]string{"Last-Event-ID": "23"})
	if ev := f.next(); ev.Name != "done" {
		t.Fatalf("%+v", ev)
	}
	// A garbage or too large Last-Event-ID does not break anything.
	g := e.stream(url, map[string]string{"Last-Event-ID": "nonsense"})
	if ch := g.chunk(); ch.Offset != 23 || !strings.HasPrefix(ch.Text, "hello\n") { // from the start
		t.Fatalf("%+v", ch)
	}
	h := e.stream(url, map[string]string{"Last-Event-ID": "99999999"})
	if ev := h.next(); ev.Name != "done" {
		t.Fatalf("%+v", ev)
	}
	_ = v
}

func TestDeploymentLogNeverStarted(t *testing.T) {
	e := newEnv(t)
	e.project("ns", false, webSvc("web"))
	var d deploymentView
	e.ok(201, "POST", depPath("ns", "prod"), nil, &d)
	e.ok(202, "POST", "/api/deployments/"+itoa(d.ID)+"/cancel", nil, nil)
	c := e.stream("/api/deployments/"+itoa(d.ID)+"/log", nil)
	if ev := c.next(); ev.Name != "done" {
		t.Fatalf("%+v", ev)
	}
	e.fail(404, "GET", "/api/deployments/999/log", nil)
}

// Every split of a multi-byte text must produce whole characters, in order.
func TestSplitComplete(t *testing.T) {
	text := "a€b😀ö日本語z"
	data := []byte(text)
	for cut := 0; cut <= len(data); cut++ {
		head, tail := splitComplete(data[:cut])
		if !utf8.Valid(head) || len(head)+len(tail) != cut {
			t.Fatalf("cut %d: head %q tail %q", cut, head, tail)
		}
		if len(tail) >= utf8.UTFMax {
			t.Fatalf("cut %d: tail too long", cut)
		}
	}
	// Bytes that cannot start a longer character are passed on, not held back.
	for _, bad := range []string{"\xff", "ab\xff", "\x80\x80", "\xc3("} {
		head, tail := splitComplete([]byte(bad))
		if len(tail) != 0 || len(head) != len(bad) {
			t.Errorf("%q: head %q tail %q", bad, head, tail)
		}
	}
	// A real prefix of a longer character waits for the rest.
	if head, tail := splitComplete([]byte("a\xe2\x82")); string(head) != "a" || len(tail) != 2 {
		t.Errorf("head %q tail %q", head, tail)
	}
}

// Bytes arrive one at a time; every event must still be valid text and the
// whole must add up.
func TestDeploymentLogByteByByte(t *testing.T) {
	e := newEnv(t)
	e.project("bb", false, webSvc("web"))
	var d deploymentView
	e.ok(201, "POST", depPath("bb", "prod"), nil, &d)
	path := rollout.LogPath(e.logDir, d.ID)
	c := e.stream("/api/deployments/"+itoa(d.ID)+"/log", nil)

	text := "日本語 😀 ö €\n"
	go func() {
		for i := range len(text) {
			appendFile(t, path, []byte{text[i]})
			time.Sleep(3 * time.Millisecond)
		}
		e.store.SetDeploymentStatus(context.Background(), d.ID, core.DeployLive, "")
	}()
	var got strings.Builder
	var last int64
	for {
		ev := c.next()
		if ev.Name == "done" {
			break
		}
		var ch chunk
		json.Unmarshal([]byte(ev.Data), &ch)
		if !utf8.ValidString(ch.Text) || strings.ContainsRune(ch.Text, utf8.RuneError) {
			t.Fatalf("broken text %q", ch.Text)
		}
		if ch.Offset != last+int64(len(ch.Text)) {
			t.Fatalf("offset %d after %d with %d bytes", ch.Offset, last, len(ch.Text))
		}
		last = ch.Offset
		got.WriteString(ch.Text)
	}
	if got.String() != text {
		t.Fatalf("got %q", got.String())
	}
}

func TestEventsStream(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Heartbeat = 40 * time.Millisecond })
	a, b := e.stream("/api/events", nil), e.stream("/api/events", nil)
	if !strings.HasPrefix(a.resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatal(a.resp.Header)
	}
	if hb := a.comment(); hb != ": ping" {
		t.Fatalf("heartbeat %q", hb)
	}
	time.Sleep(100 * time.Millisecond) // let the poller read its first version
	e.store.SetSetting(context.Background(), "x", []byte("1"))
	for _, c := range []*sseClient{a, b} {
		if ev := c.next(); ev.Name != "change" {
			t.Fatalf("%+v", ev)
		}
	}
}

func TestEventsCoalesce(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.EventsInterval = 200 * time.Millisecond })
	c := e.stream("/api/events", nil)
	time.Sleep(50 * time.Millisecond)
	for i := range 20 {
		e.store.SetSetting(context.Background(), "k", []byte{byte(i)})
	}
	c.next()
	// One poll covered all twenty writes.
	select {
	case ev := <-c.events:
		if ev.Comment == "" {
			t.Fatalf("second event %+v within one interval", ev)
		}
	case <-time.After(100 * time.Millisecond):
	}
}

func TestHubSharesOnePoller(t *testing.T) {
	e := newEnv(t)
	var unsubs []func()
	for range 50 {
		_, u := e.api.hub.subscribe()
		unsubs = append(unsubs, u)
	}
	e.api.hub.mu.Lock()
	running := e.api.hub.cancel != nil
	e.api.hub.mu.Unlock()
	if !running {
		t.Fatal("no poller")
	}
	for _, u := range unsubs {
		u()
	}
	e.api.hub.mu.Lock()
	stopped := e.api.hub.cancel == nil && len(e.api.hub.subs) == 0
	e.api.hub.mu.Unlock()
	if !stopped {
		t.Fatal("poller keeps running without listeners")
	}
}

func TestStreamLimit(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.MaxStreams = 2 })
	a, b := e.stream("/api/events", nil), e.stream("/api/events", nil)
	_, _ = a, b
	resp, err := http.Get(e.srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// Closing one frees a slot.
	a.close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := http.Get(e.srv.URL + "/api/events")
		if err != nil {
			t.Fatal(err)
		}
		code := resp.StatusCode
		resp.Body.Close()
		if code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slot not released")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func goroutines() int {
	runtime.GC()
	return runtime.NumGoroutine()
}

func TestStreamsDoNotLeakGoroutines(t *testing.T) {
	e := newEnv(t)
	e.project("lk", false, webSvc("web"))
	var d deploymentView
	e.ok(201, "POST", depPath("lk", "prod"), nil, &d)
	e.worker.logs = func(ctx context.Context, _, _ int64) (io.ReadCloser, error) {
		return newPipeLog(ctx), nil
	}
	v := e.project("lk2", false, webSvc("web"))
	e.goLive(v.Envs[0].ID)
	svc := serviceID(v, "web")

	// Warm up connection pools, then measure.
	http.DefaultClient.CloseIdleConnections()
	before := goroutines()
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var path string
			switch i % 3 {
			case 0:
				path = "/api/events"
			case 1:
				path = "/api/deployments/" + itoa(d.ID) + "/log"
			default:
				path = envPath("lk2", "prod", "/services/"+itoa(svc)+"/logs")
			}
			ctx, cancel := context.WithCancel(context.Background())
			req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+path, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				cancel()
				return
			}
			br := bufio.NewReader(resp.Body)
			br.ReadString('\n') // ": connected"
			time.Sleep(30 * time.Millisecond)
			cancel()
			resp.Body.Close()
		}()
	}
	wg.Wait()
	http.DefaultClient.CloseIdleConnections()
	e.srv.CloseClientConnections()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if n := goroutines(); n <= before+2 && len(e.api.streams) == 0 {
			break
		} else if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			t.Fatalf("goroutines: %d before, %d after, %d stream slots taken\n%s", before, n, len(e.api.streams), buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// pipeLog is a log source that stays open until closed or canceled.
type pipeLog struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	closed atomic.Bool
}

func newPipeLog(ctx context.Context) *pipeLog {
	r, w := io.Pipe()
	p := &pipeLog{r: r, w: w}
	go func() {
		<-ctx.Done()
		w.CloseWithError(ctx.Err())
	}()
	return p
}

func (p *pipeLog) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *pipeLog) Close() error               { p.closed.Store(true); p.w.Close(); return p.r.Close() }

func TestServiceLogs(t *testing.T) {
	e := newEnv(t)
	v := e.project("sl", false, webSvc("web"))
	svc := serviceID(v, "web")
	path := envPath("sl", "prod", "/services/"+itoa(svc)+"/logs")

	// Not running: a plain error, not an empty stream.
	e.fail(409, "GET", path, nil)

	var src *pipeLog
	var gotEnv, gotSvc int64
	ready := make(chan struct{})
	e.worker.logs = func(ctx context.Context, envID, svcID int64) (io.ReadCloser, error) {
		gotEnv, gotSvc = envID, svcID
		src = newPipeLog(ctx)
		close(ready)
		return src, nil
	}
	c := e.stream(path, nil)
	<-ready
	if gotEnv != v.Envs[0].ID || gotSvc != svc {
		t.Fatalf("worker asked for env %d service %d", gotEnv, gotSvc)
	}
	ö := []byte("ö")
	src.w.Write(append([]byte("line one\nw"), ö[0]))
	var l liveLog
	json.Unmarshal([]byte(c.next().Data), &l)
	if l.Text != "line one\nw" {
		t.Fatalf("%q", l.Text)
	}
	src.w.Write(append([]byte{ö[1]}, '\n'))
	json.Unmarshal([]byte(c.next().Data), &l)
	if l.Text != "ö\n" {
		t.Fatalf("%q", l.Text)
	}
	// Client leaves: the source is closed.
	c.close()
	deadline := time.Now().Add(3 * time.Second)
	for !src.closed.Load() {
		if time.Now().After(deadline) {
			t.Fatal("log source not closed after disconnect")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The container stops: the stream says so and ends.
	var src2 *pipeLog
	ready2 := make(chan struct{})
	e.worker.logs = func(ctx context.Context, _, _ int64) (io.ReadCloser, error) {
		src2 = newPipeLog(ctx)
		close(ready2)
		return src2, nil
	}
	c2 := e.stream(path, nil)
	<-ready2
	src2.w.Write([]byte("bye\n"))
	c2.next()
	src2.w.Close()
	if ev := c2.next(); ev.Name != "end" {
		t.Fatalf("%+v", ev)
	}
	if !c2.ended() {
		t.Fatal("stream did not end")
	}
	e.fail(404, "GET", envPath("sl", "prod", "/services/9999/logs"), nil)
}
