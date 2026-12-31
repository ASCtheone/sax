package cli

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// TestKubectlAutoscale runs kubectl's autoscale, get hpa and top against
// a server: the autoscaler is autoscaling/v2, TARGETS is kubectl's, and
// top finds the metrics API (which has nothing without agents).
func TestKubectlAutoscale(t *testing.T) {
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
	if code, o, eo := run("create", "deployment", "web", "--image", "nginx"); code != 0 {
		t.Fatalf("create: %d %q %q", code, o, eo)
	}
	if code, o, eo := run("autoscale", "deployment", "web", "--min", "1", "--max", "3", "--cpu", "50%"); code != 0 || !strings.Contains(o, "horizontalpodautoscaler.autoscaling/web autoscaled") {
		t.Fatalf("autoscale: %d %q %q", code, o, eo)
	}
	code, o, eo := run("get", "hpa")
	if code != 0 || !strings.Contains(o, "REFERENCE") || !strings.Contains(o, "TARGETS") || !strings.Contains(o, "Deployment/web") || !strings.Contains(o, "cpu: <unknown>/50%") {
		t.Fatalf("get hpa: %d %q %q", code, o, eo)
	}
	if code, o, _ := run("get", "horizontalpodautoscalers.v1.autoscaling", "web", "-o", "json"); code != 0 || !strings.Contains(o, `"targetCPUUtilizationPercentage": 50`) {
		t.Fatalf("get v1: %d %q", code, o)
	}
	if code, _, eo := run("top", "node"); code == 0 || !strings.Contains(eo, "metrics not available yet") {
		t.Fatalf("top: %d %q", code, eo)
	}
}
