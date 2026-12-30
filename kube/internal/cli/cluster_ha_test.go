package cli

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/agent"
)

func freePort(t *testing.T, ip string) string {
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// serveOn is a fake host whose server unit runs in this process on
// ip:port, until the test ends.
func serveOn(t *testing.T, ctx context.Context, e *Env, ip, port string) *fakeHost {
	served := make(chan int, 1)
	t.Cleanup(func() {
		select {
		case <-served:
		case <-time.After(10 * time.Second):
		}
	})
	h := newFakeHost(t, ip, func(args []string) {
		se := *e
		se.Listen = func(string) (net.Listener, error) { return net.Listen("tcp", net.JoinHostPort(ip, port)) }
		go func() { served <- Run(ctx, append([]string{"server"}, args...), se) }()
	})
	e.Host = h.Host
	return h
}

func adminClient(t *testing.T, dir string) kubernetes.Interface {
	conf, err := clientcmd.BuildConfigFromFlags("", filepath.Join(dir, kubeconfigFile))
	if err != nil {
		t.Fatal(err)
	}
	return kubernetes.NewForConfigOrDie(conf)
}

// A second server joins the control plane: it shares the store, and
// the CA.
func TestJoinControlPlane(t *testing.T) {
	ip := agent.PrimaryIP()
	if ip == "" {
		t.Skip("no network")
	}
	old := readyTimeout
	readyTimeout = 30 * time.Second
	t.Cleanup(func() { readyTimeout = old })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	e, out, errOut := testEnv(t, "sxk")
	port1 := freePort(t, ip)
	serveOn(t, ctx, &e, ip, port1)
	if code := Run(ctx, []string{"init", "--port", port1}, e); code != 0 {
		t.Fatalf("init: %d %s", code, errOut.String())
	}
	before := len(out.String())
	if code := Run(ctx, []string{"token", "create", "--control-plane"}, e); code != 0 {
		t.Fatalf("token create: %s", errOut.String())
	}
	line := strings.TrimSpace(out.String()[before:])
	if !strings.HasSuffix(line, " --control-plane") {
		t.Fatalf("token create said %q", line)
	}
	before = len(out.String())
	if code := Run(ctx, []string{"token", "list"}, e); code != 0 || !strings.Contains(out.String()[before:], "nodes, control plane") {
		t.Fatalf("token list: %q", out.String()[before:])
	}
	joinArgs := strings.Fields(strings.TrimPrefix(line, "sxk "))

	ne, nout, nerr := testEnv(t, "sxk")
	port2 := freePort(t, ip)
	nh := serveOn(t, ctx, &ne, ip, port2)
	if code := Run(ctx, append(joinArgs, "--node-name", "m2", "--port", port2), ne); code != 0 {
		t.Fatalf("join --control-plane: %d %s", code, nerr.String())
	}
	if !strings.Contains(nout.String(), "as control-plane server m2") ||
		strings.Join(nh.calls, "; ") != "daemon-reload; enable --now sax-k-server.service; daemon-reload; enable --now sax-k-agent.service" {
		t.Fatalf("join: %q %v", nout.String(), nh.calls)
	}
	ca1, _ := os.ReadFile(filepath.Join(e.DataDir, "pki", "ca.crt"))
	ca2, _ := os.ReadFile(filepath.Join(ne.DataDir, "pki", "ca.crt"))
	if string(ca1) != string(ca2) {
		t.Fatal("the servers have different CAs")
	}
	// what one server is told, the other answers
	c1, c2 := adminClient(t, e.DataDir), adminClient(t, ne.DataDir)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ha"}, Data: map[string]string{"k": "v"}}
	if _, err := c2.CoreV1().ConfigMaps("default").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := c1.CoreV1().ConfigMaps("default").Get(ctx, "ha", metav1.GetOptions{})
	if err != nil || got.Data["k"] != "v" {
		t.Fatalf("on the first server: %v %v", got, err)
	}
	// a node token does not join the control plane; nor does a server twice
	before = len(out.String())
	Run(ctx, []string{"token", "create"}, e)
	nodeArgs := strings.Fields(strings.TrimPrefix(strings.TrimSpace(out.String()[before:]), "sxk "))
	xe, _, xerr := testEnv(t, "sxk")
	xe.Host = newFakeHost(t, ip, nil).Host
	if code := Run(ctx, append(nodeArgs, "--control-plane", "--node-name", "m3"), xe); code != 1 || !strings.Contains(xerr.String(), "control-plane token") {
		t.Errorf("a node token: %d %s", code, xerr.String())
	}
	if code := Run(ctx, append(joinArgs, "--node-name", "m2", "--port", port2), ne); code != 1 {
		t.Errorf("joined twice: %d", code)
	}
}
