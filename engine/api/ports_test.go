package api

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asc/sax/engine/ports"
)

type fakePorts struct {
	mu      sync.Mutex
	current []ports.Mapping
	ch      chan struct{}
}

func (f *fakePorts) PublishedPorts() []ports.Mapping {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ports.Mapping{}, f.current...)
}

func (f *fakePorts) WatchPorts() (<-chan struct{}, func()) { return f.ch, func() {} }

func (f *fakePorts) set(ms ...ports.Mapping) {
	f.mu.Lock()
	f.current = ms
	f.mu.Unlock()
	f.ch <- struct{}{}
}

func TestPublishedPorts(t *testing.T) {
	fp := &fakePorts{ch: make(chan struct{}, 1), current: []ports.Mapping{{ContainerID: "c1", Proto: "tcp", HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80}}}
	s := newTestServer(fakeBackend{fakeImages: &fakeImages{}, fakeContainers: &fakeContainers{}, fakeNetworks: &fakeNetworks{}, fakePorts: fp})
	rec := do(t, s, http.MethodGet, "/sax/ports")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"host_port":8080`) || strings.Contains(rec.Body.String(), "Target") {
		t.Fatalf("snapshot = %d %s", rec.Code, rec.Body)
	}
	srv := httptest.NewServer(s)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/sax/ports?watch=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	next := func() PortSnapshot {
		t.Helper()
		done := make(chan PortSnapshot, 1)
		go func() {
			var snap PortSnapshot
			if sc.Scan() {
				_ = json.Unmarshal(sc.Bytes(), &snap)
			}
			done <- snap
		}()
		select {
		case s := <-done:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("no snapshot")
		}
		return PortSnapshot{}
	}
	if first := next(); len(first.Ports) != 1 || first.Ports[0].HostPort != 8080 {
		t.Fatalf("first = %+v", first)
	}
	fp.set()
	if second := next(); second.Ports == nil || len(second.Ports) != 0 {
		t.Fatalf("after unpublish = %+v", second)
	}
}

func TestCloseEndsPortWatch(t *testing.T) {
	fp := &fakePorts{ch: make(chan struct{}, 1)}
	s := newTestServer(fakeBackend{fakeImages: &fakeImages{}, fakeContainers: &fakeContainers{}, fakeNetworks: &fakeNetworks{}, fakePorts: fp})
	srv := httptest.NewServer(s)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/sax/ports?watch=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(done) }()
	s.Close()
	s.Close() // idempotent
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not end on Close")
	}
}
