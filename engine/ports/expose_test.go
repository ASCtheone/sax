package ports

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type fakeExposer struct {
	mu      sync.Mutex
	exposed map[string]bool
	fail    error
}

func (f *fakeExposer) Expose(hostIP string, port uint16) (func() error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	k := net.JoinHostPort(hostIP, strconv.Itoa(int(port)))
	f.exposed[k] = true
	return func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.exposed, k)
		return nil
	}, nil
}

// Under rootlesskit, each published port is also exposed on the host, and
// withdrawn with its listener.
func TestExposedPublish(t *testing.T) {
	x := &fakeExposer{exposed: map[string]bool{}}
	p := NewWithExposer(Loopback, x)
	ms, err := p.Publish("c1", netip.MustParseAddr("127.0.0.1"), []Binding{
		{HostIP: "127.0.0.1", ContainerPort: 80}, {ContainerPort: 81}, {HostIP: "10.0.0.5", ContainerPort: 82}})
	if err != nil {
		t.Fatal(err)
	}
	// on the host: the address asked for, not all addresses
	for i, ip := range []string{"127.0.0.1", "0.0.0.0", "10.0.0.5"} {
		k := net.JoinHostPort(ip, strconv.Itoa(int(ms[i].HostPort)))
		if !x.exposed[k] {
			t.Fatalf("%s not exposed: %v", k, x.exposed)
		}
	}
	if len(x.exposed) != 3 {
		t.Fatalf("exposed %v", x.exposed)
	}
	p.Unpublish("c1")
	if len(x.exposed) != 0 {
		t.Fatalf("still exposed after unpublish: %v", x.exposed)
	}
}

// A port the host side refuses is not published, and its listener closes.
func TestExposeFails(t *testing.T) {
	x := &fakeExposer{exposed: map[string]bool{}, fail: errors.New("permission denied (ip_unprivileged_port_start)")}
	p := NewWithExposer(Loopback, x)
	_, err := p.Publish("c1", netip.MustParseAddr("127.0.0.1"), []Binding{{HostPortLow: 18099, HostPortHigh: 18099, ContainerPort: 80}})
	if err == nil || !strings.Contains(err.Error(), "ip_unprivileged_port_start") {
		t.Fatalf("published although the host side failed, or its error is hidden: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:18099")
	if err != nil {
		t.Fatalf("listener left open: %v", err)
	}
	ln.Close()
}

// fakeRootlesskit serves rootlesskit's /info with the given port driver.
func fakeRootlesskit(t *testing.T, driver string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rk") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/info") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"apiVersion":"1.1.1","portDriver":{"driver":%q,"protos":["tcp"]}}`, driver)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

// With the builtin port driver the engine exposes each port itself; with
// pasta's implicit one the network driver forwards them.
func TestRootlesskitExposes(t *testing.T) {
	for driver, want := range map[string]bool{"builtin": true, "slirp4netns": true, "implicit": false, "none": false} {
		rk, err := NewRootlesskit(fakeRootlesskit(t, driver))
		if err != nil {
			t.Fatal(err)
		}
		got, err := rk.Exposes()
		if err != nil || got != want {
			t.Errorf("%s: Exposes() = %v, %v; want %v", driver, got, err, want)
		}
	}
}
