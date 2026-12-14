package egress

import (
	"net/http"
	"sync"
	"testing"
	"time"
)

type decisions struct {
	mu  sync.Mutex
	got []Decision
}

func (d *decisions) add(x Decision) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.got = append(d.got, x)
}

func (d *decisions) all() []Decision {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Decision(nil), d.got...)
}

func TestDecisionsRecorded(t *testing.T) {
	up := echoServer()
	defer up.Close()
	port := portOf(t, up)
	var d decisions
	p := &Proxy{Policy: mustPolicy(t, "allowed.test,127.0.0.1"), Lookup: testLookup, OnDecision: d.add}
	proxy := startProxyWith(t, p, MaxConns)
	c := proxyClient(proxy)
	if code, _ := get(t, c, "http://allowed.test:"+port+"/", nil); code != 200 {
		t.Fatalf("allowed: %d", code)
	}
	if code, _ := get(t, c, "http://denied.test/", nil); code != http.StatusForbidden {
		t.Fatalf("denied: %d", code)
	}
	waitFor(t, func() bool { return len(d.all()) == 2 })
	got := d.all()
	if a := got[0]; a.Action != "allow" || a.Method != "GET" || a.Target != "allowed.test:"+port || a.Client == "" || time.Since(a.Time) > time.Minute {
		t.Errorf("allow: %+v", a)
	}
	if x := got[1]; x.Action != "deny" || x.Target != "denied.test:80" || x.Reason == "" {
		t.Errorf("deny: %+v", x)
	}
}

// A new policy applies to the next connection, without a restart.
func TestSetPolicy(t *testing.T) {
	up := echoServer()
	defer up.Close()
	port := portOf(t, up)
	p := &Proxy{Policy: mustPolicy(t, ""), Lookup: testLookup}
	proxy := startProxyWith(t, p, MaxConns)
	c := proxyClient(proxy)
	if code, _ := get(t, c, "http://allowed.test:"+port+"/", nil); code != http.StatusForbidden {
		t.Fatalf("deny-all: %d", code)
	}
	p.SetPolicy(mustPolicy(t, "allowed.test,127.0.0.1"))
	if code, _ := get(t, c, "http://allowed.test:"+port+"/", nil); code != 200 {
		t.Fatalf("after SetPolicy: %d", code)
	}
	if got := p.CurrentPolicy().String(); got != "allowed.test,127.0.0.1" {
		t.Errorf("current policy %q", got)
	}
}
