package agent

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
)

type probeServer struct {
	host string
	port int
	mu   sync.Mutex
	h    string
}

func (s *probeServer) lastHost() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.h
}

// httptestServer answers with the status its X-Want header asks for.
func httptestServer(t *testing.T) *probeServer {
	s := &probeServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if s.h == "" {
			s.h = r.Host // the first request's
		}
		s.mu.Unlock()
		code, _ := strconv.Atoi(r.Header.Get("X-Want"))
		if code == 0 {
			code = 200
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	host, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	s.host = host
	s.port, _ = strconv.Atoi(port)
	return s
}
