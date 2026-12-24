package cmmonitor

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// fakeEngine serves the Docker API endpoints the monitor uses on a unix
// socket. Events sent with emit reach the open /events streams.
type fakeEngine struct {
	mu         sync.Mutex
	down       bool
	containers []Container
	subs       []chan Event
	queries    []string // the /events and /containers/json queries
	sock       string
	srv        *httptest.Server
}

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cmmon") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeEngine{sock: filepath.Join(dir, "e.sock")}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewUnstartedServer(f.handler())
	f.srv.Listener.Close()
	f.srv.Listener = ln
	f.srv.Start()
	t.Cleanup(func() { f.closeStreams(); f.srv.Close() })
	return f
}

func (f *fakeEngine) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_ping", func(w http.ResponseWriter, _ *http.Request) {
		if f.isDown() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("OK"))
	})
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.queries = append(f.queries, r.URL.RawQuery)
		cs := append([]Container{}, f.containers...)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(cs)
	})
	mux.HandleFunc("GET /events", f.events)
	return mux
}

func (f *fakeEngine) events(w http.ResponseWriter, r *http.Request) {
	ch := make(chan Event, 16)
	f.mu.Lock()
	f.queries = append(f.queries, r.URL.RawQuery)
	f.subs = append(f.subs, ch)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	enc := json.NewEncoder(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			_ = enc.Encode(e)
			w.(http.Flusher).Flush()
		}
	}
}

func (f *fakeEngine) isDown() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.down
}

func (f *fakeEngine) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeEngine) setContainers(cs []Container) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers = cs
}

// subscribers is how many event streams are open.
func (f *fakeEngine) subscribers() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs)
}

func (f *fakeEngine) emit(e Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.subs {
		ch <- e
	}
}

// closeStreams ends the open event streams (an engine restart).
func (f *fakeEngine) closeStreams() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.subs {
		close(ch)
	}
	f.subs = nil
}

func (f *fakeEngine) allQueries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}
