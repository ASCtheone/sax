package api

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"time"
)

// BuildKit serves the builder endpoints docker build and buildx's docker
// driver use: /grpc (BuildKit's control API) and /session.
type BuildKit interface {
	ServeGRPC(conn net.Conn)
	ServeSession(ctx context.Context, conn net.Conn, header http.Header) error
}

// builderVersion is what /_ping announces: 2 is BuildKit. Without one it
// says nothing (1 would send the CLI to the legacy POST /build).
func (s *Server) builderVersion() string {
	if s.cfg.BuildKit != nil {
		return "2"
	}
	return ""
}

func (s *Server) buildGRPC(w http.ResponseWriter, r *http.Request) {
	conn, ok := s.upgradeH2C(w, r)
	if !ok {
		return
	}
	s.cfg.BuildKit.ServeGRPC(conn)
}

func (s *Server) buildSession(w http.ResponseWriter, r *http.Request) {
	conn, ok := s.upgradeH2C(w, r)
	if !ok {
		return
	}
	defer conn.Close()
	if err := s.cfg.BuildKit.ServeSession(r.Context(), conn, r.Header); err != nil {
		s.log.Printf("build session: %v", err)
	}
}

// upgradeH2C answers an Upgrade: h2c request with 101 and hands over the
// raw connection, as dockerd does for its builder endpoints.
func (s *Server) upgradeH2C(w http.ResponseWriter, r *http.Request) (net.Conn, bool) {
	if s.cfg.BuildKit == nil {
		writeError(w, http.StatusNotFound, "this sax engine has no builder: BuildKit is not configured")
		return nil, false
	}
	if r.Header.Get("Upgrade") != "h2c" {
		writeError(w, http.StatusBadRequest, "expected Upgrade: h2c")
		return nil, false
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeError(w, http.StatusInternalServerError, "connection cannot be hijacked")
		return nil, false
	}
	raw, rw, err := hj.Hijack()
	if err != nil {
		s.log.Printf("hijack %s: %v", r.URL.Path, err)
		return nil, false
	}
	_ = raw.SetDeadline(time.Time{}) // a build outlives the server's request timeouts
	if _, err := raw.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: h2c\r\n\r\n")); err != nil {
		_ = raw.Close()
		return nil, false
	}
	return bufferedConn{Conn: raw, r: rw.Reader}, true
}

// bufferedConn reads what the HTTP server already buffered first.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
