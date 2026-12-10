package ports

import (
	"bufio"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
)

// echoServer answers each line with "echo: line".
func echoServer(t *testing.T) netip.AddrPort {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				fmt.Fprintf(c, "echo: %s", line)
			}()
		}
	}()
	return netip.MustParseAddrPort(ln.Addr().String())
}

// localProxy listens on loopback only, so tests never open 0.0.0.0.
func localProxy() *Proxy { return NewWithListen(Loopback) }

func freePort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

func ask(t *testing.T, port uint16) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(int(port)), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintln(c, "hi")
	line, _ := bufio.NewReader(c).ReadString('\n')
	return line
}

func TestPublishForwards(t *testing.T) {
	srv := echoServer(t)
	p := localProxy()
	watch, stop := p.Watch()
	defer stop()
	fixed := freePort(t)
	ms, err := p.Publish("c1", srv.Addr(), []Binding{
		{HostPortLow: fixed, HostPortHigh: fixed, ContainerPort: srv.Port()},
		{HostIP: "127.0.0.1", ContainerPort: srv.Port()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ms[0].HostPort != fixed || ms[0].HostIP != "0.0.0.0" || ms[0].Proto != "tcp" || ms[1].HostIP != "127.0.0.1" {
		t.Fatalf("mappings = %+v", ms)
	}
	if ms[1].HostPort < EphemeralLow || ms[1].HostPort > EphemeralHigh {
		t.Fatalf("ephemeral port %d", ms[1].HostPort)
	}
	select {
	case <-watch:
	default:
		t.Fatal("no change signal")
	}
	for _, m := range ms {
		if got := ask(t, m.HostPort); got != "echo: hi\n" {
			t.Fatalf("via %d = %q", m.HostPort, got)
		}
	}
	if snap := p.Snapshot(); len(snap) != 2 {
		t.Fatalf("snapshot = %+v", snap)
	}
	// the same host port for another container is taken
	_, err = p.Publish("c2", srv.Addr(), []Binding{{HostPortLow: fixed, HostPortHigh: fixed, ContainerPort: 80}})
	if err == nil || !strings.Contains(err.Error(), "port is already allocated") {
		t.Fatalf("conflict = %v", err)
	}
	if _, err := p.Publish("c1", srv.Addr(), nil); err == nil {
		t.Fatal("publishing twice must fail")
	}
	p.Unpublish("c1")
	p.Unpublish("c1")
	if len(p.Snapshot()) != 0 {
		t.Fatal("unpublish left mappings")
	}
	if _, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(int(fixed)), time.Second); err == nil {
		t.Fatal("listener still open")
	}
}

func TestPublishAllOrNothing(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	bp := uint16(busy.Addr().(*net.TCPAddr).Port)
	p := localProxy()
	first := freePort(t)
	_, err = p.Publish("c1", netip.MustParseAddr("10.0.0.2"), []Binding{
		{HostPortLow: first, HostPortHigh: first, ContainerPort: 80},
		{HostPortLow: bp, HostPortHigh: bp, ContainerPort: 81},
	})
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(int(bp))) {
		t.Fatalf("busy port = %v", err)
	}
	if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(int(first))); err != nil {
		t.Fatalf("the first port was not released: %v", err)
	} else {
		ln.Close()
	}
	// a range skips the busy port
	ms, err := p.Publish("c2", netip.MustParseAddr("10.0.0.2"), []Binding{{HostPortLow: bp, HostPortHigh: bp + 5, ContainerPort: 80}})
	if err != nil || ms[0].HostPort == bp || ms[0].HostPort > bp+5 {
		t.Fatalf("range = %+v %v", ms, err)
	}
	if _, err := p.Publish("c3", netip.MustParseAddr("10.0.0.2"), []Binding{{HostPortLow: bp, HostPortHigh: bp, ContainerPort: 80}}); err == nil {
		t.Fatal("busy port in a one-port range")
	}
	p.listen = func(string, string) (net.Listener, error) { return nil, fmt.Errorf("nope") }
	if _, err := p.Publish("c4", netip.MustParseAddr("10.0.0.2"), []Binding{{HostPortLow: 40000, HostPortHigh: 40002, ContainerPort: 80}}); err == nil ||
		!strings.Contains(err.Error(), "all ports are allocated") {
		t.Fatalf("exhausted range = %v", err)
	}
}

func TestDeadTargetClosesClient(t *testing.T) {
	p := localProxy()
	ms, err := p.Publish("c1", netip.MustParseAddr("127.0.0.1"), []Binding{{ContainerPort: freePort(t)}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Unpublish("c1")
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(ms[0].HostPort)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("expected the connection to close")
	}
}

func TestBindAddr(t *testing.T) {
	for in, want := range map[string]string{"": "0.0.0.0", "0.0.0.0": "0.0.0.0", "127.0.0.1": "127.0.0.1", "::1": "127.0.0.1", "192.168.1.5": "0.0.0.0", "::": "0.0.0.0"} {
		if got := bindAddr(in); got != want {
			t.Errorf("bindAddr(%q) = %s, want %s", in, got, want)
		}
	}
}

// holdServer accepts and keeps connections open until the test ends.
func holdServer(t *testing.T) netip.AddrPort {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	return netip.MustParseAddrPort(ln.Addr().String())
}

func TestUnpublishDropsConnections(t *testing.T) {
	srv := holdServer(t)
	p := localProxy()
	ms, err := p.Publish("c1", srv.Addr(), []Binding{{ContainerPort: srv.Port()}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(ms[0].HostPort)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	time.Sleep(100 * time.Millisecond) // let the proxy dial the container
	p.Unpublish("c1")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("connection survived unpublish: %v", err)
	}
}

// flakyListener fails its first Accepts with a temporary error.
type flakyListener struct {
	net.Listener
	fails int
}

func (f *flakyListener) Accept() (net.Conn, error) {
	if f.fails > 0 {
		f.fails--
		return nil, fmt.Errorf("accept: too many open files")
	}
	return f.Listener.Accept()
}

func TestAcceptErrorsAreRetried(t *testing.T) {
	srv := echoServer(t)
	p := NewWithListen(func(network, addr string) (net.Listener, error) {
		ln, err := Loopback(network, addr)
		if err != nil {
			return nil, err
		}
		return &flakyListener{Listener: ln, fails: 3}, nil
	})
	ms, err := p.Publish("c1", srv.Addr(), []Binding{{ContainerPort: srv.Port()}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Unpublish("c1")
	if got := ask(t, ms[0].HostPort); got != "echo: hi\n" {
		t.Fatalf("after accept errors = %q", got)
	}
}
