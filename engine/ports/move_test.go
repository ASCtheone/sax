package ports

import (
	"bufio"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"
)

// tagServer answers each line with "tag: line".
func tagServer(t *testing.T, tag string) netip.AddrPort {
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
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					fmt.Fprintf(c, "%s: %s", tag, line)
				}
			}()
		}
	}()
	return netip.MustParseAddrPort(ln.Addr().String())
}

func TestMoveSwitchesNewConnections(t *testing.T) {
	old, next := tagServer(t, "old"), tagServer(t, "new")
	_ = next
	p := localProxy()
	ms, err := p.Publish("old", old.Addr(), []Binding{{HostPortLow: 0, ContainerPort: old.Port()}})
	if err != nil {
		t.Fatal(err)
	}
	port := ms[0].HostPort

	// An open connection keeps talking to the old container.
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(int(port)), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	fmt.Fprintln(c, "a")
	if line, _ := r.ReadString('\n'); line != "old: a\n" {
		t.Fatalf("before: %q", line)
	}

	// TestMoveTargetsNewAddress checks where new connections go; this
	// one checks the open connection and the bookkeeping.
	moved, err := p.Move("old", "new", next.Addr())
	if err != nil {
		t.Fatal(err)
	}
	if moved[0].ContainerID != "new" || moved[0].HostPort != port {
		t.Fatalf("moved %+v", moved)
	}
	if got := p.Snapshot(); len(got) != 1 || got[0].ContainerID != "new" {
		t.Fatalf("snapshot %+v", got)
	}

	fmt.Fprintln(c, "b")
	if line, _ := r.ReadString('\n'); line != "old: b\n" {
		t.Fatalf("open connection after the move: %q", line)
	}
	p.Unpublish("old") // a no-op now: old's ports belong to new
	if got := p.Snapshot(); len(got) != 1 {
		t.Fatalf("unpublishing old dropped new's ports: %+v", got)
	}
	p.Unpublish("new")
}

func TestMoveTargetsNewAddress(t *testing.T) {
	// Both servers on one port number, on two loopback addresses, as two
	// containers on a bridge are.
	port := freePort(t)
	lnOld, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer lnOld.Close()
	lnNew, err := net.Listen("tcp", "127.0.0.2:"+strconv.Itoa(int(port)))
	if err != nil {
		t.Skipf("no 127.0.0.2 here: %v", err)
	}
	defer lnNew.Close()
	serve := func(ln net.Listener, tag string) {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			fmt.Fprintf(c, "%s\n", tag)
			c.Close()
		}
	}
	go serve(lnOld, "old")
	go serve(lnNew, "new")
	p := localProxy()
	ms, err := p.Publish("old", netip.MustParseAddr("127.0.0.1"), []Binding{{ContainerPort: port}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Unpublish("new")
	if _, err := p.Move("old", "new", netip.MustParseAddr("127.0.0.2")); err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(int(ms[0].HostPort)), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if line, _ := bufio.NewReader(c).ReadString('\n'); line != "new\n" {
		t.Fatalf("after the move: %q", line)
	}
}

func TestMoveRefuses(t *testing.T) {
	srv := echoServer(t)
	p := localProxy()
	if _, err := p.Publish("a", srv.Addr(), []Binding{{ContainerPort: srv.Port()}}); err != nil {
		t.Fatal(err)
	}
	defer p.Unpublish("a")
	if _, err := p.Publish("b", srv.Addr(), []Binding{{ContainerPort: srv.Port()}}); err != nil {
		t.Fatal(err)
	}
	defer p.Unpublish("b")
	cases := []struct {
		name     string
		from, to string
		target   netip.Addr
	}{
		{"nothing published", "zzz", "y", srv.Addr()},
		{"target publishes", "a", "b", srv.Addr()},
		{"no address", "a", "y", netip.Addr{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := p.Move(tc.from, tc.to, tc.target); err == nil {
				t.Fatal("moved")
			}
		})
	}
}
