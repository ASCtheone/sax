package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"golang.org/x/net/websocket"
)

// errHandshake: the websocket handshake failed and its error was answered.
var errHandshake = errors.New("websocket handshake failed")

// attachWebsocket is GET /containers/{id}/attach/ws, as dockerd serves it:
// never multiplexed (stdout and stderr share the socket), binary frames,
// and the streams the client asked for (API ≥ 1.42; the engine needs 1.44).
func (s *Server) attachWebsocket(w http.ResponseWriter, r *http.Request, ref string) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeError(w, http.StatusBadRequest, "not a websocket handshake: 'upgrade' token not found in 'Upgrade' header")
		return
	}
	q := r.URL.Query()
	o := AttachOptions{Stdin: parseBool(q.Get("stdin")), Stdout: parseBool(q.Get("stdout")), Stderr: parseBool(q.Get("stderr")),
		Stream: parseBool(q.Get("stream")), Logs: parseBool(q.Get("logs")), DetachKeys: q.Get("detachKeys")}
	ws := newWSAttach(w, r)
	err := s.backend.AttachContainer(ws.ctx, ref, o, ws.open)
	ws.close()
	if !ws.started && err != nil {
		writeErr(w, err)
	}
}

// wsAttach upgrades the request on first open and holds the websocket
// until close; like the hijacker, its context ends when the client goes.
type wsAttach struct {
	w       http.ResponseWriter
	r       *http.Request
	ctx     context.Context
	cancel  context.CancelFunc
	started bool
	release chan struct{} // closed when the backend is done
	served  chan struct{} // closed when the websocket server returned
}

func newWSAttach(w http.ResponseWriter, r *http.Request) *wsAttach {
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	return &wsAttach{w: w, r: r, ctx: ctx, cancel: cancel, release: make(chan struct{}), served: make(chan struct{})}
}

func (a *wsAttach) open(bool) (Streams, error) {
	a.started = true
	conns := make(chan *websocket.Conn, 1)
	srv := websocket.Server{Handler: func(c *websocket.Conn) {
		c.PayloadType = websocket.BinaryFrame
		conns <- c
		<-a.release
	}}
	go func() {
		defer close(a.served)
		// x/net panics if the connection cannot be hijacked; outside the
		// request goroutine nothing else would recover that
		defer func() {
			if p := recover(); p != nil {
				log.Printf("attach websocket: %v", p)
			}
		}()
		srv.ServeHTTP(a.w, a.r)
	}()
	select {
	case c := <-conns:
		out := gone{Conn: c, cancel: a.cancel}
		return Streams{Stdin: c, Stdout: out, Stderr: out}, nil
	case <-a.served:
		return Streams{}, errHandshake
	}
}

// close lets the websocket handler return, which closes the connection,
// and waits for the server so the response is not used after return.
func (a *wsAttach) close() {
	a.cancel()
	close(a.release)
	if a.started {
		<-a.served
	}
}
