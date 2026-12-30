package failover

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/asc/sax/kube/internal/pki"
)

// fakeDial answers for the addresses in up, and records what it tried.
type fakeDial struct {
	mu    sync.Mutex
	up    map[string]bool
	tried []string
}

func (f *fakeDial) dial(_ context.Context, _, addr string) (net.Conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tried = append(f.tried, addr)
	if !f.up[addr] {
		return nil, errors.New(addr + " down")
	}
	c, s := net.Pipe()
	s.Close()
	return c, nil
}

func TestDialer(t *testing.T) {
	file := filepath.Join(t.TempDir(), File)
	d := New(file, "10.0.0.1:6443")
	f := &fakeDial{up: map[string]bool{"10.0.0.1:6443": true}}
	d.dial = f.dial
	if _, err := d.DialContext(context.Background(), "tcp", "ignored:1"); err != nil {
		t.Fatal(err)
	}
	if err := d.Set([]string{"10.0.0.3:6443", "10.0.0.1:6443", "10.0.0.2:6443", "bad"}); err != nil {
		t.Fatal(err)
	}
	if got := d.Servers(); !slices.Equal(got, []string{"10.0.0.1:6443", "10.0.0.2:6443", "10.0.0.3:6443"}) {
		t.Fatalf("servers = %v", got)
	}
	// the first fails: the next answers, and is tried first after
	f.up = map[string]bool{"10.0.0.2:6443": true, "10.0.0.3:6443": true}
	f.tried = nil
	if _, err := d.DialContext(context.Background(), "tcp", "x:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DialContext(context.Background(), "tcp", "x:1"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.0.0.1:6443", "10.0.0.2:6443", "10.0.0.2:6443"}; !slices.Equal(f.tried, want) {
		t.Fatalf("tried %v, want %v", f.tried, want)
	}
	f.up = nil
	if _, err := d.DialContext(context.Background(), "tcp", "x:1"); err == nil || !strings.Contains(err.Error(), "no API server answered") {
		t.Fatalf("all down: %v", err)
	}
	// saved, and loaded by the next dialer, seed first if new
	b, _ := os.ReadFile(file)
	if string(b) != "10.0.0.1:6443\n10.0.0.2:6443\n10.0.0.3:6443\n" {
		t.Fatalf("file = %q", b)
	}
	if got := New(file, "10.0.0.9:6443").Servers(); len(got) != 4 || got[0] != "10.0.0.9:6443" {
		t.Fatalf("loaded = %v", got)
	}
	if err := d.Set(nil); err != nil || len(d.Servers()) != 3 {
		t.Fatal("an empty list replaced the servers")
	}
	// no servers at all: the address asked for
	e := New("", "")
	e.dial = (&fakeDial{up: map[string]bool{"y:1": true}}).dial
	if _, err := e.DialContext(context.Background(), "tcp", "y:1"); err != nil {
		t.Fatal(err)
	}
	if err := (&Dialer{file: filepath.Join(file, "not-a-dir", "x")}).Set([]string{"a:1"}); err == nil {
		t.Fatal("saved under a file")
	}
}

func TestConfigureAndHostPort(t *testing.T) {
	if !slices.Contains(pki.APIServerNames, ServerName) {
		t.Fatalf("servers' certificates do not hold %s", ServerName)
	}
	conf := &rest.Config{Host: "https://10.0.0.1:6443"}
	Configure(conf, New("", "10.0.0.1:6443"))
	if conf.Dial == nil || conf.TLSClientConfig.ServerName != ServerName {
		t.Fatalf("conf = %+v", conf.TLSClientConfig)
	}
	for in, want := range map[string]string{"https://10.0.0.1:6443": "10.0.0.1:6443", "https://k.example.com": "k.example.com:443"} {
		if got, err := HostPort(in); err != nil || got != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	if _, err := HostPort("nope"); err == nil {
		t.Error("not a URL")
	}
}

func TestFollow(t *testing.T) {
	port, yes, no := int32(6443), true, false
	es := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"},
		Ports: []discoveryv1.EndpointPort{{Port: &port}},
		Endpoints: []discoveryv1.Endpoint{
			{Addresses: []string{"10.0.0.2"}, Conditions: discoveryv1.EndpointConditions{Ready: &yes}},
			{Addresses: []string{"10.0.0.3"}, Conditions: discoveryv1.EndpointConditions{Ready: &no}},
			{Addresses: []string{"10.0.0.1"}},
		}}
	client := fake.NewClientset(es)
	d := New("", "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Follow(ctx, client, d, t.Logf); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Equal(d.Servers(), []string{"10.0.0.1:6443", "10.0.0.2:6443"}) {
		if time.Now().After(deadline) {
			t.Fatalf("servers = %v", d.Servers())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if got := SliceServers(&discoveryv1.EndpointSlice{}); got != nil {
		t.Fatalf("a slice without ports: %v", got)
	}
}

func TestSetAsideAndConns(t *testing.T) {
	d := New("", "")
	f := &fakeDial{up: map[string]bool{"a:1": true, "b:1": true}}
	d.dial = f.dial
	if err := d.Set([]string{"a:1", "b:1"}); err != nil {
		t.Fatal(err)
	}
	ca, err := d.DialContext(context.Background(), "tcp", "x:1")
	if err != nil {
		t.Fatal(err)
	}
	// set aside: its connection closes, the next goes elsewhere
	d.SetAside("a:1", time.Now().Add(time.Minute))
	if tracked(d, ca) {
		t.Fatal("the set-aside server's connection is still open")
	}
	cb, err := d.DialContext(context.Background(), "tcp", "x:1")
	if err != nil || cb.(*conn).addr != "b:1" {
		t.Fatalf("dialed %v %v", cb, err)
	}
	// none other answers: the set-aside one, after all
	f.up = map[string]bool{"a:1": true}
	if c, err := d.DialContext(context.Background(), "tcp", "x:1"); err != nil || c.(*conn).addr != "a:1" {
		t.Fatalf("dialed %v %v", c, err)
	}
	// a server that leaves the list: its connections close
	if err := d.Set([]string{"a:1", "c:1"}); err != nil {
		t.Fatal(err)
	}
	if tracked(d, cb) {
		t.Fatal("a removed server's connection is still open")
	}
	_ = cb.Close() // twice is fine
	d.mu.Lock()
	n := len(d.conns)
	d.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d connections tracked", n)
	}
}

// tracked is whether the dialer still holds c open.
func tracked(d *Dialer, c net.Conn) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.conns[c.(*conn)]
	return ok
}

func TestProbe(t *testing.T) {
	old := ProbeEvery
	ProbeEvery = 10 * time.Millisecond
	t.Cleanup(func() { ProbeEvery = old })
	d := New("", "")
	d.dial = (&fakeDial{up: map[string]bool{"a:1": true, "b:1": true}}).dial
	_ = d.Set([]string{"a:1", "b:1"})
	var mu sync.Mutex
	asked := map[string]int{}
	check := func(_ context.Context, addr string) error {
		mu.Lock()
		defer mu.Unlock()
		asked[addr]++
		if addr == "a:1" {
			return errors.New("no quorum")
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Probe(ctx, d, check, t.Logf); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for d.current() != "b:1" {
		if time.Now().After(deadline) {
			t.Fatal("a:1 not set aside")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if asked["a:1"] != 1 || asked["b:1"] == 0 {
		t.Fatalf("asked %v", asked)
	}
}

func TestReadyCheck(t *testing.T) {
	ready := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" || !ready {
			http.Error(w, "not ready: no quorum", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	// the kubeconfig names another server; the check goes to addr
	check := ReadyCheck(&rest.Config{Host: "https://10.255.255.1:6443", TLSClientConfig: rest.TLSClientConfig{Insecure: true}})
	if err := check(context.Background(), addr); err != nil {
		t.Fatal(err)
	}
	ready = false
	if err := check(context.Background(), addr); err == nil || !strings.Contains(err.Error(), "no quorum") {
		t.Fatalf("not ready: %v", err)
	}
	if err := check(context.Background(), "127.0.0.1:1"); err == nil {
		t.Fatal("nothing there")
	}
}
