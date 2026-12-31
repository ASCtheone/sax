package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/pki"
)

// syncBuffer is a bytes.Buffer safe for the server goroutine and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Reset()
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testEnv(t *testing.T, prog string) (Env, *syncBuffer, *syncBuffer) {
	var out, errOut syncBuffer
	return Env{
		Build:   apiserver.Build{Version: "v1.25.0"},
		Getenv:  func(k string) string { return map[string]string{ProgEnv: prog}[k] },
		Out:     &out,
		ErrOut:  &errOut,
		DataDir: filepath.Join(t.TempDir(), "k"),
		Listen:  func(string) (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") },
	}, &out, &errOut
}

func TestVersionAndHelp(t *testing.T) {
	e, out, _ := testEnv(t, "sxk")
	if code := Run(context.Background(), []string{"version"}, e); code != 0 || out.String() != "sxk v1.25.0 (Kubernetes API 1.37)\n" {
		t.Fatalf("version: %d %q", code, out.String())
	}
	e, out, _ = testEnv(t, "sax k")
	if code := Run(context.Background(), []string{"v"}, e); code != 0 || !strings.HasPrefix(out.String(), "sax k v1.25.0") {
		t.Fatalf("v: %d %q", code, out.String())
	}
	e, out, _ = testEnv(t, "sxk")
	if code := Run(context.Background(), []string{"help"}, e); code != 0 || !strings.Contains(out.String(), "usage: sxk version") ||
		!strings.Contains(out.String(), "sudo sxk kubeconfig > ~/.kube/config") || !strings.Contains(out.String(), "sxk is short for sax k.") {
		t.Fatalf("help: %d %q", code, out.String())
	}
	e, out, _ = testEnv(t, "")
	if code := Run(context.Background(), []string{"--help"}, e); code != 0 || !strings.Contains(out.String(), "usage: sax k version") {
		t.Fatalf("--help: %d %q", code, out.String())
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "usage: sxk version"},
		{[]string{"bogus"}, 2, `sxk: unknown command "bogus"`},
		{[]string{"agent", "--data-dir", "/nonexistent-sax-k"}, 1, "sxk agent: kubeconfig /nonexistent-sax-k/admin.kubeconfig"},
		{[]string{"agent", "--labels", "novalue"}, 2, `"novalue" isn't KEY=VALUE`},
		{[]string{"agent", "--engine", "tcp://10.0.0.1:2375"}, 2, "only a unix socket is supported"},
		{[]string{"server", "--nope"}, 2, "sxk server: flag provided but not defined"},
		{[]string{"server", "extra"}, 2, `unexpected argument "extra"`},
		{[]string{"server", "--listen", "nohost"}, 2, `--listen "nohost"`},
		{[]string{"server", "--cluster-cidr", "10.1.0.0/16", "--node-cidr-size", "12"}, 2, "doesn't fit cluster CIDR"},
		{[]string{"server", "--service-cidr", "10.96.0.1/12"}, 2, "service CIDR"},
		{[]string{"server", "--advertise-address", "fd00::1"}, 2, "--advertise-address"},
		{[]string{"server", "--node-grace-period", "10ms"}, 2, "--node-grace-period"},
		{[]string{"agent", "--wireguard", "tun"}, 2, "--wireguard"},
		{[]string{"kubeconfig"}, 1, "no kubeconfig in"},
		{[]string{"kubeconfig", "x"}, 2, `unexpected argument "x"`},
	}
	for _, c := range cases {
		e, _, errOut := testEnv(t, "sxk")
		if code := Run(context.Background(), c.args, e); code != c.code || !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%v: %d %q", c.args, code, errOut.String())
		}
	}
	e, _, errOut := testEnv(t, "sxk")
	e.Listen = func(string) (net.Listener, error) { return nil, errors.New("address in use") }
	if code := Run(context.Background(), []string{"server"}, e); code != 1 || !strings.Contains(errOut.String(), "sxk server: address in use") {
		t.Fatalf("listen: %d %q", code, errOut.String())
	}
	// a data directory that can't be made
	e, _, errOut = testEnv(t, "sxk")
	blocked := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocked, nil, 0o644)
	if code := Run(context.Background(), []string{"server", "--data-dir", filepath.Join(blocked, "k")}, e); code != 1 {
		t.Fatalf("blocked data dir: %d %q", code, errOut.String())
	}
}

func TestServer(t *testing.T) {
	e, out, errOut := testEnv(t, "sxk")
	ready := make(chan string, 1)
	e.Ready = func(url string) { ready <- url }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"server", "--host", "k.example.com, 10.0.0.9"}, e) }()
	var url string
	select {
	case url = <-ready:
	case code := <-done:
		t.Fatalf("server exited %d: %s", code, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("server not ready")
	}
	certs := pki.New(filepath.Join(e.DataDir, "pki"))
	adminTLS, err := certs.AdminTLS()
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: adminTLS}}
	resp, err := client.Get(url + "/api/v1/namespaces/default")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"name":"default"`) {
		t.Fatalf("authenticated: %d %s", resp.StatusCode, body)
	}
	anon := &http.Client{Transport: &http.Transport{TLSClientConfig: adminTLS.Clone()}}
	anon.Transport.(*http.Transport).TLSClientConfig.Certificates = nil
	if resp, err := anon.Get(url + "/api/v1/namespaces"); err != nil || resp.StatusCode != 401 {
		t.Fatalf("anonymous: %v %v", resp, err)
	}
	if code := Run(context.Background(), []string{"kubeconfig"}, e); code != 0 ||
		!strings.Contains(out.String(), "server: https://127.0.0.1:6443") || !strings.Contains(out.String(), "client-key-data:") {
		t.Fatalf("kubeconfig: %d %q", code, out.String())
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(errOut.String(), "kubeconfig in "+filepath.Join(e.DataDir, kubeconfigFile)) {
			t.Fatalf("code %d %q", code, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop")
	}
	if fi, err := os.Stat(filepath.Join(e.DataDir, kubeconfigFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("kubeconfig file: %v %v", fi, err)
	}
}

func TestHostsAndDataDir(t *testing.T) {
	for _, c := range []struct {
		listen, extra string
		want          string
	}{
		{"127.0.0.1", "", "127.0.0.1"},
		{"0.0.0.0", "", "127.0.0.1"},
		{"::", "k.example.com", "k.example.com"},
		{"", "a, b", "a,b"},
		{"10.0.0.2", "a", "10.0.0.2,a"},
	} {
		if got := strings.Join(hostsFor(c.listen, c.extra), ","); got != c.want {
			t.Errorf("hostsFor(%q, %q) = %q, want %q", c.listen, c.extra, got, c.want)
		}
	}
	if DefaultDataDir(0, "/home/u") != "/var/lib/sax/k" || DefaultDataDir(501, "/home/u") != "/home/u/.sax/k" {
		t.Error("DefaultDataDir")
	}
}

func TestAdvertiseAddr(t *testing.T) {
	for _, c := range []struct {
		flag  string
		hosts []string
		want  string
	}{
		{"", []string{"localhost", "127.0.0.1", "k.example.com", "192.0.2.5"}, "192.0.2.5:6443"},
		{"198.51.100.7", []string{"192.0.2.5"}, "198.51.100.7:6443"},
		{"", []string{"localhost", "0.0.0.0"}, ""},
		{"bogus", nil, ""},
	} {
		got, ok := advertiseAddr(c.flag, c.hosts, "6443")
		if ok != (c.want != "") || ok && got.String() != c.want {
			t.Errorf("%q %v: %v %v", c.flag, c.hosts, got, ok)
		}
	}
	if _, ok := advertiseAddr("", []string{"192.0.2.5"}, "http"); ok {
		t.Error("a port that isn't one")
	}
}
