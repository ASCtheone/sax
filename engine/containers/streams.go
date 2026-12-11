package containers

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
)

// fanout copies every write to all subscribers; a subscriber whose write
// fails is dropped. Writes never fail, so container output never blocks on
// a vanished client.
type fanout struct {
	mu   sync.Mutex
	subs map[int]io.Writer
	next int
}

func (f *fanout) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, w := range f.subs {
		if _, err := w.Write(p); err != nil {
			delete(f.subs, k)
		}
	}
	return len(p), nil
}

// add subscribes w; the returned func unsubscribes.
func (f *fanout) add(w io.Writer) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subs == nil {
		f.subs = map[int]io.Writer{}
	}
	k := f.next
	f.next++
	f.subs[k] = w
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.subs, k)
	}
}

// hub is a container's live I/O, shared by every attach session and kept
// across restarts.
type hub struct {
	stdout, stderr fanout

	mu    sync.Mutex
	stdin *stdinPipe
}

// stdinPipe feeds attach sessions' input to the container. It exists
// before the container starts so early input waits instead of vanishing.
type stdinPipe struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	closed bool
}

func (h *hub) pipeLocked() *stdinPipe {
	if h.stdin == nil {
		r, w := io.Pipe()
		h.stdin = &stdinPipe{r: r, w: w}
	}
	return h.stdin
}

// stdinReader is the reader to hand the next task.
func (h *hub) stdinReader() io.Reader {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pipeLocked().r
}

// writeStdin blocks until the container reads p (or the pipe closes).
func (h *hub) writeStdin(p []byte) error {
	h.mu.Lock()
	pipe := h.pipeLocked()
	h.mu.Unlock()
	_, err := pipe.w.Write(p)
	return err
}

// closeStdin delivers EOF to the container (now or when it starts).
func (h *hub) closeStdin() {
	h.mu.Lock()
	defer h.mu.Unlock()
	pipe := h.pipeLocked()
	pipe.closed = true
	_ = pipe.w.Close()
}

func (h *hub) stdinClosed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stdin != nil && h.stdin.closed
}

// resetStdin drops the pipe after an exit; the next start gets a new one.
func (h *hub) resetStdin() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stdin != nil {
		_ = h.stdin.w.Close()
		_ = h.stdin.r.Close()
		h.stdin = nil
	}
}

// defaultDetachKeys is docker's ctrl-p,ctrl-q.
var defaultDetachKeys = []byte{16, 17}

// parseDetachKeys reads docker's "ctrl-p,ctrl-q" / "a,ctrl-@" syntax.
func parseDetachKeys(s string) ([]byte, error) {
	if s == "" {
		return defaultDetachKeys, nil
	}
	var out []byte
	for _, k := range strings.Split(s, ",") {
		switch {
		case len(k) == 1:
			out = append(out, k[0])
		case strings.HasPrefix(k, "ctrl-") && len(k) == 6:
			c := k[5]
			switch {
			case c >= 'a' && c <= 'z':
				out = append(out, c-'a'+1)
			case c == '@':
				out = append(out, 0)
			case c >= '[' && c <= '_':
				out = append(out, c-'['+27)
			default:
				return nil, fmt.Errorf("invalid detach key: %s", k)
			}
		default:
			return nil, fmt.Errorf("invalid detach key: %s", k)
		}
	}
	return out, nil
}

// detachScanner passes input through, holding back a partial detach
// sequence; it reports when the whole sequence was typed.
type detachScanner struct {
	keys    []byte
	pending []byte
}

// scan returns the bytes to forward and whether the user detached. On a
// mismatch it forwards the oldest held byte and re-matches the rest, so a
// sequence like a,a,b is found in "aaab".
func (d *detachScanner) scan(p []byte) ([]byte, bool) {
	if len(d.keys) == 0 { // no sequence: everything passes
		return p, false
	}
	var out bytes.Buffer
	for _, c := range p {
		d.pending = append(d.pending, c)
		for len(d.pending) > 0 && !bytes.HasPrefix(d.keys, d.pending) {
			out.WriteByte(d.pending[0])
			d.pending = d.pending[1:]
		}
		if len(d.pending) == len(d.keys) {
			d.pending = d.pending[:0]
			return out.Bytes(), true
		}
	}
	return out.Bytes(), false
}

// multiWriter writes to every writer; unlike io.MultiWriter it keeps going
// past a failing one (the log never fails container output).
func multiWriter(ws ...io.Writer) io.Writer { return multi(ws) }

type multi []io.Writer

func (m multi) Write(p []byte) (int, error) {
	for _, w := range m {
		_, _ = w.Write(p)
	}
	return len(p), nil
}
