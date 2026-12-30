package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

// Streams are an attached client's stdin and output.
type Streams struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// OpenStreams hijacks the connection once the backend knows whether the
// process has a TTY (raw stream) or not (multiplexed frames). Errors
// returned by the backend before calling it become normal HTTP errors.
type OpenStreams func(tty bool) (Streams, error)

// AttachOptions is POST /containers/{id}/attach.
type AttachOptions struct {
	Stdin, Stdout, Stderr bool
	Stream, Logs          bool
	DetachKeys            string
}

// ExecStartOptions is POST /exec/{id}/start.
type ExecStartOptions struct {
	Detach      bool
	Tty         bool
	ConsoleSize *[2]uint
}

// ContainerIO attaches to containers and runs processes in them.
type ContainerIO interface {
	AttachContainer(ctx context.Context, ref string, o AttachOptions, open OpenStreams) error
	ResizeContainer(ctx context.Context, ref string, height, width uint) error
	CreateExec(ctx context.Context, ref string, req container.ExecCreateRequest) (container.ExecCreateResponse, error)
	StartExec(ctx context.Context, id string, o ExecStartOptions, open OpenStreams) error
	InspectExec(ctx context.Context, id string) (container.ExecInspectResponse, error)
	ResizeExec(ctx context.Context, id string, height, width uint) error
}

// hijacker takes over the HTTP connection on first open.
//
// Its context is not the request's: net/http cancels that one as soon as
// a read on the hijacked connection hits EOF, which is just the client
// half-closing its input (the docker CLI does so at once without -i). The
// session context ends only when writing to the client fails.
type hijacker struct {
	w      http.ResponseWriter
	r      *http.Request
	conn   net.Conn
	ctx    context.Context
	cancel context.CancelFunc
}

func newHijacker(w http.ResponseWriter, r *http.Request) *hijacker {
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	return &hijacker{w: w, r: r, ctx: ctx, cancel: cancel}
}

// gone wraps the client connection: a failed write means it went away.
type gone struct {
	net.Conn
	cancel context.CancelFunc
}

// clientWriteTimeout bounds a write to a stalled client, so it cannot hold
// up container output (and other attached clients) forever.
const clientWriteTimeout = 30 * time.Second

func (g gone) Write(p []byte) (int, error) {
	_ = g.Conn.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
	n, err := g.Conn.Write(p)
	if err != nil {
		g.cancel()
	}
	return n, err
}

func (h *hijacker) open(tty bool) (Streams, error) {
	hj, ok := h.w.(http.Hijacker)
	if !ok {
		return Streams{}, fmt.Errorf("connection cannot be hijacked")
	}
	if err := h.discardBody(); err != nil {
		return Streams{}, err
	}
	raw, rw, err := hj.Hijack()
	if err != nil {
		return Streams{}, fmt.Errorf("hijack: %w", err)
	}
	h.conn = raw
	conn := gone{Conn: raw, cancel: h.cancel}
	ct := multiplexedType
	if tty {
		ct = rawStreamType
	}
	status := "HTTP/1.1 200 OK\r\nContent-Type: " + ct + "\r\n\r\n"
	if h.r.Header.Get("Upgrade") != "" {
		status = "HTTP/1.1 101 UPGRADED\r\nContent-Type: " + ct + "\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"
	}
	if _, err := conn.Write([]byte(status)); err != nil {
		return Streams{}, fmt.Errorf("write upgrade: %w", err)
	}
	st := Streams{Stdin: reader(rw.Reader)}
	if tty {
		st.Stdout, st.Stderr = conn, conn
		return st, nil
	}
	mu := &sync.Mutex{}
	st.Stdout = &frameWriter{w: conn, stream: "stdout", mu: mu}
	st.Stderr = &frameWriter{w: conn, stream: "stderr", mu: mu}
	return st, nil
}

// discardBody reads what is left of a declared request body, so that
// stdin starts after it: the connection's buffered bytes go to the
// process once hijacked.
func (h *hijacker) discardBody() error {
	if h.r.ContentLength <= 0 {
		return nil
	}
	n, err := io.Copy(io.Discard, io.LimitReader(h.r.Body, maxAuthBody+1))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if n > maxAuthBody {
		return errs.Invalid("request body too large")
	}
	return nil
}

func reader(r *bufio.Reader) io.Reader { return r }

// done closes a hijacked connection, or answers err if the backend failed
// before hijacking.
func (h *hijacker) done(err error) {
	h.cancel()
	if h.conn != nil {
		if cw, ok := h.conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		_ = h.conn.Close()
		return
	}
	if err != nil {
		writeErr(h.w, err)
	}
}

// frameWriter writes Docker's multiplexed frames for one stream.
type frameWriter struct {
	w      io.Writer
	stream string
	mu     *sync.Mutex
}

func (f *frameWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.w.Write(frame(f.stream, p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *Server) attachContainer(w http.ResponseWriter, r *http.Request, ref string) {
	q := r.URL.Query()
	o := AttachOptions{
		Stdin: parseBool(q.Get("stdin")), Stdout: parseBool(q.Get("stdout")), Stderr: parseBool(q.Get("stderr")),
		Stream: parseBool(q.Get("stream")), Logs: parseBool(q.Get("logs")), DetachKeys: q.Get("detachKeys"),
	}
	h := newHijacker(w, r)
	h.done(s.backend.AttachContainer(h.ctx, ref, o, h.open))
}

func parseSize(q map[string][]string) (uint, uint, error) {
	get := func(k string) (uint, error) {
		v := ""
		if len(q[k]) > 0 {
			v = q[k][0]
		}
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil {
			return 0, errs.Invalid("invalid " + k + ": " + v)
		}
		return uint(n), nil
	}
	h, err := get("h")
	if err != nil {
		return 0, 0, err
	}
	w, err := get("w")
	return h, w, err
}

func (s *Server) resizeContainer(w http.ResponseWriter, r *http.Request, ref string) {
	h, wd, err := parseSize(r.URL.Query())
	if err == nil {
		err = s.backend.ResizeContainer(r.Context(), ref, h, wd)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) createExec(w http.ResponseWriter, r *http.Request, ref string) {
	var req container.ExecCreateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxCreateBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid exec config: "+err.Error())
		return
	}
	resp, err := s.backend.CreateExec(r.Context(), ref, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

// exec routes /exec/{id}/start|json|resize.
func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	id, action, _ := pathCut(r.URL.Path, "/exec/")
	switch {
	case action == "start" && r.Method == http.MethodPost:
		var o ExecStartOptions
		if r.ContentLength != 0 {
			var req container.ExecStartRequest
			if err := json.NewDecoder(io.LimitReader(r.Body, maxAuthBody)).Decode(&req); err != nil && err != io.EOF {
				writeError(w, http.StatusBadRequest, "invalid exec start config: "+err.Error())
				return
			}
			o = ExecStartOptions{Detach: req.Detach, Tty: req.Tty, ConsoleSize: req.ConsoleSize}
		}
		if o.Detach {
			if err := s.backend.StartExec(r.Context(), id, o, nil); err != nil {
				writeErr(w, err)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		h := newHijacker(w, r)
		h.done(s.backend.StartExec(h.ctx, id, o, h.open))
	case action == "json" && r.Method == http.MethodGet:
		resp, err := s.backend.InspectExec(r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	case action == "resize" && r.Method == http.MethodPost:
		h, wd, err := parseSize(r.URL.Query())
		if err == nil {
			err = s.backend.ResizeExec(r.Context(), id, h, wd)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		s.notImplemented(w, r)
	}
}

func pathCut(path, prefix string) (string, string, bool) {
	rest := path[min(len(prefix), len(path)):]
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' {
			return rest[:i], rest[i+1:], true
		}
	}
	return rest, "", false
}
