package cli

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startServer runs a sax k server for a test and returns its env (whose
// data dir has the admin kubeconfig).
func startServer(t *testing.T) Env {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0") // the kubeconfig names the port
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	e, _, errOut := testEnv(t, "")
	home := t.TempDir()
	e.Getenv = func(k string) string { return map[string]string{"HOME": home}[k] }
	e.Listen = func(a string) (net.Listener, error) { return net.Listen("tcp", a) }
	ready := make(chan string, 1)
	e.Ready = func(url string) { ready <- url }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"server", "--listen", addr, "--controllers=false"}, e) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-ready:
	case code := <-done:
		t.Fatalf("server exited %d: %s", code, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("server not ready")
	}
	e.Ready = nil
	return e
}

func TestDashboardServesTheCluster(t *testing.T) {
	e := startServer(t)
	urls := make(chan string, 1)
	e.Ready = func(u string) { urls <- u }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"dashboard"}, e) }() // the machine's admin kubeconfig
	var url string
	select {
	case url = <-urls:
	case code := <-done:
		t.Fatalf("dashboard exited %d", code)
	case <-time.After(10 * time.Second):
		t.Fatal("dashboard not ready")
	}
	if !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.Contains(url, "/?token=") {
		t.Fatalf("url %q", url)
	}
	base, token, _ := strings.Cut(url, "/?token=")
	get := func(path, tok string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := get("/api/overview", ""); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %d", res.StatusCode)
	}
	res := get("/api/overview", token)
	var o struct {
		Namespaces []struct{ Name string } `json:"namespaces"`
	}
	b, _ := io.ReadAll(res.Body)
	if err := json.Unmarshal(b, &o); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("overview: %d %v %s", res.StatusCode, err, b)
	}
	res.Body.Close()
	found := false
	for _, n := range o.Namespaces {
		found = found || n.Name == "default"
	}
	if !found {
		t.Errorf("namespaces %+v", o.Namespaces)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("dashboard did not stop")
	}
}

func TestDashboardFlagsAndFailures(t *testing.T) {
	e, _, errOut := testEnv(t, "")
	home := t.TempDir()
	e.Getenv = func(k string) string { return map[string]string{"HOME": home}[k] }
	if code := Run(context.Background(), []string{"dashboard", "extra"}, e); code != 2 {
		t.Errorf("an argument: %d", code)
	}
	if code := Run(context.Background(), []string{"dashboard"}, e); code != 1 || !strings.Contains(errOut.String(), "no cluster to show") {
		t.Errorf("no kubeconfig: %d %q", code, errOut.String())
	}
	kc := filepath.Join(t.TempDir(), "kc")
	conf := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: 'https://127.0.0.1:1'}}]\n" +
		"users: [{name: alice, user: {token: x}}]\ncontexts: [{name: a, context: {cluster: c, user: alice}}]\ncurrent-context: a\n"
	if err := os.WriteFile(kc, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Listen = func(string) (net.Listener, error) { return nil, errString("no ports") }
	if code := Run(context.Background(), []string{"dashboard", "--kubeconfig", kc}, e); code != 1 || !strings.Contains(errOut.String(), "no ports") {
		t.Errorf("listen fails: %d %q", code, errOut.String())
	}
	if code := Run(context.Background(), []string{"dashboard", "--kubeconfig", kc, "--context", "nope"}, e); code != 1 {
		t.Errorf("a missing context: %d", code)
	}
	if _, who, err := dashboardConfig(Env{Getenv: func(k string) string { return map[string]string{"KUBECONFIG": kc}[k] }}, "", ""); err != nil ||
		who != `the kubeconfig's user "alice"` {
		t.Errorf("$KUBECONFIG: %q %v", who, err)
	}
}

func TestDashboardWarnsBeyondThisMachine(t *testing.T) {
	e, out, errOut := testEnv(t, "")
	kc := filepath.Join(t.TempDir(), "kc")
	conf := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: 'https://127.0.0.1:1'}}]\n" +
		"users: [{name: u, user: {token: x}}]\ncontexts: [{name: a, context: {cluster: c, user: u}}]\ncurrent-context: a\n"
	if err := os.WriteFile(kc, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Listen = func(string) (net.Listener, error) { return net.Listen("tcp", "0.0.0.0:0") }
	ctx, cancel := context.WithCancel(context.Background())
	e.Ready = func(string) { cancel() }
	if code := Run(ctx, []string{"dashboard", "--kubeconfig", kc, "--listen", "0.0.0.0:0"}, e); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "reachable from other machines") || !strings.Contains(out.String(), `acts as the kubeconfig's user "u"`) {
		t.Errorf("out %q err %q", out.String(), errOut.String())
	}
}

type errString string

func (e errString) Error() string { return string(e) }
