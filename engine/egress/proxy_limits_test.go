package egress

import (
	"context"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startProxyWith serves p on a limited listener.
func startProxyWith(t *testing.T, p *Proxy, limit int) *url.URL {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(p)
	go func() { _ = srv.Serve(LimitListener(ln, limit)) }()
	t.Cleanup(func() { _ = srv.Close(); p.Close() })
	u, _ := url.Parse("http://" + ln.Addr().String())
	return u
}

// echoListener echoes every connection until closed.
func echoListener(t *testing.T) net.Listener {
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
			go func() { _, _ = io.Copy(c, c); c.Close() }()
		}
	}()
	return ln
}

func mustPolicy(t *testing.T, spec string) Policy {
	t.Helper()
	p, err := ParsePolicy(spec)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConnectZonedLoopbackDenied(t *testing.T) {
	up := echoListener(t)
	port := up.Addr().(*net.TCPAddr).Port
	proxy := startProxyWith(t, &Proxy{Policy: mustPolicy(t, "*")}, 8)
	for _, target := range []string{"[::1%25lo]:" + strconv.Itoa(port), "[::1%lo0]:22", "[fe80::1%25eth0]:22"} {
		line, c, _ := rawConnect(t, proxy, target, "")
		c.Close()
		// 403 from the policy, or 400 where Go's server refuses the URL
		if !strings.HasPrefix(line, "HTTP/1.1 403") && !strings.HasPrefix(line, "HTTP/1.1 400") {
			t.Errorf("CONNECT %s: %q", target, line)
		}
	}
}

func TestAddressRulePortByName(t *testing.T) {
	up := echoListener(t)
	port := up.Addr().(*net.TCPAddr).Port
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	proxy := startProxyWith(t, &Proxy{Policy: mustPolicy(t, "*, 127.0.0.1:"+strconv.Itoa(port)), Lookup: lookup}, 8)
	line, c, _ := rawConnect(t, proxy, "local.test:"+strconv.Itoa(port), "")
	c.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatalf("listed port: %q", line)
	}
	line, c, _ = rawConnect(t, proxy, "local.test:"+strconv.Itoa(port+1), "")
	c.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 403") {
		t.Fatalf("other port by name: %q", line)
	}
}

func TestDenyPrefixWins(t *testing.T) {
	up := echoListener(t)
	proxy := startProxyWith(t, &Proxy{Policy: mustPolicy(t, "127.0.0.1"),
		Deny: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}, 8)
	line, c, _ := rawConnect(t, proxy, up.Addr().String(), "")
	c.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 403") {
		t.Fatalf("host address: %q", line)
	}
}

func TestCloseEndsTunnels(t *testing.T) {
	up := echoListener(t)
	p := &Proxy{Policy: mustPolicy(t, "127.0.0.1")}
	proxy := startProxyWith(t, p, 8)
	line, c, br := rawConnect(t, proxy, up.Addr().String(), "")
	defer c.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatal(line)
	}
	_, _ = br.ReadString('\n')
	waitFor(t, func() bool { return p.Tunnels() == 1 })
	p.Close()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := br.ReadByte(); err == nil {
		t.Fatal("tunnel still open after Close")
	}
	if p.Tunnels() != 0 {
		t.Fatal("tunnels left")
	}
	line, c2, _ := rawConnect(t, proxy, up.Addr().String(), "")
	c2.Close()
	if strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatal("a closed proxy must not tunnel")
	}
}

func TestIdleTunnelEnds(t *testing.T) {
	up := echoListener(t)
	p := &Proxy{Policy: mustPolicy(t, "127.0.0.1"), IdleTimeout: 200 * time.Millisecond}
	proxy := startProxyWith(t, p, 8)
	line, c, br := rawConnect(t, proxy, up.Addr().String(), "ping\n")
	defer c.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatal(line)
	}
	_, _ = br.ReadString('\n')
	if got, _ := br.ReadString('\n'); got != "ping\n" {
		t.Fatalf("echo %q", got)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	start := time.Now()
	if _, err := br.ReadByte(); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("idle tunnel not closed: %v after %v", err, time.Since(start))
	}
	if p.idleTimeout() != 200*time.Millisecond || (&Proxy{}).idleTimeout() != defaultIdleTimeout {
		t.Fatal("idle timeout default")
	}
}

func TestLimitListener(t *testing.T) {
	up := echoListener(t)
	proxy := startProxyWith(t, &Proxy{Policy: mustPolicy(t, "127.0.0.1")}, 1)
	line, c, _ := rawConnect(t, proxy, up.Addr().String(), "")
	if !strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatal(line)
	}
	// the second client waits for the first one's slot
	c2, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_, _ = io.WriteString(c2, "CONNECT "+up.Addr().String()+" HTTP/1.1\r\nHost: x\r\n\r\n")
	_ = c2.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := c2.Read(make([]byte, 1)); err == nil {
		t.Fatal("over the limit, a client must wait")
	}
	c.Close()
	_ = c2.SetReadDeadline(time.Now().Add(3 * time.Second))
	b := make([]byte, 12)
	if _, err := io.ReadFull(c2, b); err != nil || string(b) != "HTTP/1.1 200" {
		t.Fatalf("after the slot freed: %q %v", b, err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met")
}
