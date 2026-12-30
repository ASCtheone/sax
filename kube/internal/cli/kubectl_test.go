package cli

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKubectlVerbs(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	e, out, errOut := testEnv(t, "")
	home := t.TempDir()
	e.Getenv = func(k string) string { return map[string]string{"HOME": home}[k] }
	e.Listen = func(a string) (net.Listener, error) { return net.Listen("tcp", a) }
	ready := make(chan string, 1)
	e.Ready = func(url string) { ready <- url }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"server", "--listen", addr}, e) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-ready:
	case code := <-done:
		t.Fatalf("server exited %d: %s", code, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("server not ready")
	}
	run := func(args ...string) (int, string, string) {
		o, eo := len(out.String()), len(errOut.String())
		code := Run(ctx, args, e)
		return code, out.String()[o:], errOut.String()[eo:]
	}
	// no kubeconfig anywhere: the machine's admin one
	if code, o, eo := run("get", "namespaces", "-o", "name"); code != 0 || !strings.Contains(o, "namespace/default") {
		t.Fatalf("get: %d %q %q", code, o, eo)
	}
	if code, o, eo := run("create", "deployment", "web", "--image", "nginx", "--replicas", "1"); code != 0 || !strings.Contains(o, "created") {
		t.Fatalf("create: %d %q %q", code, o, eo)
	}
	if code, o, _ := run("scale", "deployment", "web", "--replicas", "3"); code != 0 || !strings.Contains(o, "scaled") {
		t.Fatalf("scale: %d %q", code, o)
	}
	if code, o, _ := run("kubectl", "get", "deploy", "web", "-o", "jsonpath={.spec.replicas}"); code != 0 || o != "3" {
		t.Fatalf("kubectl get: %d %q", code, o)
	}
	if code, o, _ := run("delete", "deployment", "web"); code != 0 || !strings.Contains(o, "deleted") {
		t.Fatalf("delete: %d %q", code, o)
	}
	// a failure is an exit code, not the end of the process
	if code, _, eo := run("get", "nonsense"); code != 1 || !strings.Contains(eo, "nonsense") {
		t.Fatalf("failure: %d %q", code, eo)
	}
	if code, _, eo := run("get", "pods", "--bogus-flag"); code == 0 || !strings.Contains(eo, "bogus-flag") {
		t.Fatalf("bad flag: %d %q", code, eo)
	}
}

func TestDefaultKubeconfig(t *testing.T) {
	e, _, _ := testEnv(t, "")
	home := t.TempDir()
	env := map[string]string{"HOME": home}
	e.Getenv = func(k string) string { return env[k] }
	if got := defaultKubeconfig(e); got != "" {
		t.Errorf("none here: %q", got)
	}
	if err := os.MkdirAll(e.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	node := filepath.Join(e.DataDir, nodeKubeconfigFile)
	os.WriteFile(node, nil, 0o600)
	if got := defaultKubeconfig(e); got != node {
		t.Errorf("node's: %q", got)
	}
	admin := filepath.Join(e.DataDir, kubeconfigFile)
	os.WriteFile(admin, nil, 0o600)
	if got := defaultKubeconfig(e); got != admin {
		t.Errorf("admin's first: %q", got)
	}
	os.MkdirAll(filepath.Join(home, ".kube"), 0o700)
	os.WriteFile(filepath.Join(home, ".kube", "config"), nil, 0o600)
	if got := defaultKubeconfig(e); got != "" {
		t.Errorf("~/.kube/config is kubectl's: %q", got)
	}
	env["KUBECONFIG"] = "/elsewhere"
	if got := defaultKubeconfig(e); got != "" {
		t.Errorf("$KUBECONFIG is kubectl's: %q", got)
	}
}
