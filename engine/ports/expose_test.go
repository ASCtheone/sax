package ports

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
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
	p := NewWithListen(WithExposer(Loopback, x))
	ms, err := p.Publish("c1", netip.MustParseAddr("127.0.0.1"), []Binding{{HostIP: "127.0.0.1", ContainerPort: 80}, {ContainerPort: 81}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		k := net.JoinHostPort(bindAddr(m.HostIP), strconv.Itoa(int(m.HostPort)))
		if !x.exposed[k] {
			t.Fatalf("%s not exposed: %v", k, x.exposed)
		}
	}
	p.Unpublish("c1")
	if len(x.exposed) != 0 {
		t.Fatalf("still exposed after unpublish: %v", x.exposed)
	}
}

// A port the host side refuses is not published, and its listener closes.
func TestExposeFails(t *testing.T) {
	x := &fakeExposer{exposed: map[string]bool{}, fail: errors.New("port in use on the host")}
	p := NewWithListen(WithExposer(Loopback, x))
	if _, err := p.Publish("c1", netip.MustParseAddr("127.0.0.1"), []Binding{{HostPortLow: 18099, HostPortHigh: 18099, ContainerPort: 80}}); err == nil {
		t.Fatal("published although the host side failed")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:18099")
	if err != nil {
		t.Fatalf("listener left open: %v", err)
	}
	ln.Close()
}
