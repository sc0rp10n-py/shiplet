package build

import (
	"bytes"
	"io"
	"sort"
	"strings"
	"sync"
)

const (
	minSecretLen = 4
	// A line longer than this is flushed early, keeping enough bytes back to
	// catch a secret that straddles the cut.
	maxPendingLine = 64 << 10
)

type masker struct {
	mu       sync.Mutex
	w        io.Writer
	replacer *strings.Replacer
	keep     int // longest secret minus one
	pending  []byte
	err      error
}

// NewMasker returns a writer that replaces every occurrence of the given
// secret values with "***" before passing text to w. Values shorter than 4
// bytes are ignored, longer ones win over shorter ones, and a multi-line value
// is masked line by line. It works on whole lines, so a value split over two
// writes is still found. Close writes out the last partial line; it does not
// close w.
func NewMasker(w io.Writer, values []string) io.WriteCloser {
	seen := map[string]bool{}
	var pieces []string
	for _, v := range values {
		for _, line := range strings.Split(strings.ReplaceAll(v, "\r\n", "\n"), "\n") {
			if len(line) >= minSecretLen && !seen[line] {
				seen[line] = true
				pieces = append(pieces, line)
			}
		}
	}
	sort.SliceStable(pieces, func(i, j int) bool { return len(pieces[i]) > len(pieces[j]) })
	m := &masker{w: w}
	if len(pieces) > 0 {
		pairs := make([]string, 0, 2*len(pieces))
		for _, p := range pieces {
			pairs = append(pairs, p, "***")
		}
		m.replacer = strings.NewReplacer(pairs...)
		m.keep = len(pieces[0]) - 1
	}
	return m
}

func (m *masker) mask(b []byte) []byte {
	if m.replacer == nil {
		return b
	}
	return []byte(m.replacer.Replace(string(b)))
}

func (m *masker) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return 0, m.err
	}
	m.pending = append(m.pending, p...)
	// Complete lines can be masked and written.
	if i := bytes.LastIndexByte(m.pending, '\n'); i >= 0 {
		if err := m.emit(m.mask(m.pending[:i+1])); err != nil {
			return 0, err
		}
		m.pending = append(m.pending[:0], m.pending[i+1:]...)
	}
	// A very long unfinished line: mask it all, write all but the tail that
	// could still be the start of a secret.
	if len(m.pending) > maxPendingLine {
		masked := m.mask(m.pending)
		cut := max(len(masked)-m.keep, 0)
		if err := m.emit(masked[:cut]); err != nil {
			return 0, err
		}
		m.pending = append(m.pending[:0], masked[cut:]...)
	}
	return len(p), nil
}

func (m *masker) emit(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	_, m.err = m.w.Write(b)
	return m.err
}

func (m *masker) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	err := m.emit(m.mask(m.pending))
	m.pending = nil
	return err
}
