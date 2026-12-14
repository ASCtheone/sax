package networks

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

func TestSetEgressPolicy(t *testing.T) {
	m, _ := newTestNets(t)
	ctx := context.Background()
	plain, _ := m.Create(network.CreateRequest{Name: "plain"})
	n, err := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("127.0.0.0/24", "127.0.0.1"),
		Options: map[string]string{OptEgressAllow: "", OptEgressCreds: "api.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetEgressPolicy(plain.Name, "a.test"); errs.Status(err) != 400 {
		t.Errorf("not a sandbox network: %v", err)
	}
	if _, err := m.SetEgressPolicy(n.Name, "http://x"); errs.Status(err) != 400 {
		t.Errorf("bad rule: %v", err)
	}
	if _, err := m.SetEgressPolicy("nope", ""); !errs.IsNotFound(err) {
		t.Errorf("unknown network: %v", err)
	}
	up, _ := net.Listen("tcp", "127.0.0.1:0")
	defer up.Close()
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if _, err := m.Attach(ctx, "c1", n, "eth0", netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	addr := m.EgressAddr(n.ID)
	if got := connectStatus(t, addr, up.Addr().String()); !strings.Contains(got, " 403") {
		t.Fatalf("before: %q", got)
	}
	// the credential hosts stay allowed whatever the new list says
	pol, err := m.SetEgressPolicy(n.ID, "127.0.0.1")
	if err != nil || pol != "127.0.0.1,api.test:443" {
		t.Fatalf("policy %q %v", pol, err)
	}
	if got, _ := m.Get(n.ID); got.Options[OptEgressAllow] != pol {
		t.Errorf("stored %q", got.Options[OptEgressAllow])
	}
	if got := connectStatus(t, addr, up.Addr().String()); !strings.Contains(got, " 200") {
		t.Fatalf("after: %q", got)
	}
	// a restarted engine serves the stored list
	m.Close()
	m2, err := New(m.o)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if _, err := m2.Attach(ctx, "c2", n, "eth1", netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	if got := connectStatus(t, m2.EgressAddr(n.ID), up.Addr().String()); !strings.Contains(got, " 200") {
		t.Fatalf("after a restart: %q", got)
	}
}

func TestEgressLog(t *testing.T) {
	m, _ := newTestNets(t)
	ctx := context.Background()
	n, _ := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("127.0.0.0/24", "127.0.0.1"),
		Options: map[string]string{OptEgressAllow: ""}})
	if _, err := m.EgressLog("plain-nope", 10); !errs.IsNotFound(err) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := m.Attach(ctx, "c1", n, "eth0", netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	watch, stop, err := m.WatchEgress(n.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	addr := m.EgressAddr(n.ID)
	for i := 0; i < 3; i++ {
		connectStatus(t, addr, fmt.Sprintf("host%d.test:443", i))
	}
	select {
	case d := <-watch:
		if d.Action != "deny" || d.Target != "host0.test:443" {
			t.Errorf("watched %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing watched")
	}
	got, err := m.EgressLog(n.Name, 2)
	if err != nil || len(got) != 2 || got[1].Target != "host2.test:443" {
		t.Fatalf("tail 2: %+v %v", got, err)
	}
	if all, _ := m.EgressLog(n.Name, 0); len(all) != 3 {
		t.Errorf("all: %d", len(all))
	}
}

func TestDecisionLogBounded(t *testing.T) {
	l := newDecisionLog()
	for i := 0; i < maxDecisions+10; i++ {
		l.add(egress.Decision{Target: fmt.Sprint(i)})
	}
	got := l.tail(0)
	if len(got) != maxDecisions || got[0].Target != "10" || got[len(got)-1].Target != fmt.Sprint(maxDecisions+9) {
		t.Errorf("%d entries, first %s", len(got), got[0].Target)
	}
	// a follower that doesn't read loses entries, never blocks the proxy
	ch, stop := l.watch()
	defer stop()
	for i := 0; i < watchBuffer+5; i++ {
		l.add(egress.Decision{})
	}
	if len(ch) != watchBuffer {
		t.Errorf("buffered %d", len(ch))
	}
}

// Removing the network ends its followers.
func TestWatchEndsWithNetwork(t *testing.T) {
	l := newDecisionLog()
	ch, stop := l.watch()
	l.close()
	if _, ok := <-ch; ok {
		t.Fatal("channel open after close")
	}
	stop() // after close: no panic
	l.add(egress.Decision{})
	if ch2, _ := l.watch(); func() bool { _, ok := <-ch2; return ok }() {
		t.Error("watch after close")
	}
}
