package cli

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/agent"
)

// fakeHost is a machine whose systemctl starts the server unit in this
// process.
type fakeHost struct {
	*Host
	mu    sync.Mutex
	calls []string
}

func newFakeHost(t *testing.T, ip string, serve func(args []string)) *fakeHost {
	dir := t.TempDir()
	f := &fakeHost{}
	f.Host = &Host{EtcDir: filepath.Join(dir, "etc"), UnitDir: filepath.Join(dir, "units"), Executable: "/usr/local/bin/sax-k",
		Root: func() bool { return true }, NodeIP: func() string { return ip }, Hostname: func() (string, error) { return "Machine-1", nil },
		UnitState: func(context.Context, string) string { return "active" }}
	f.Systemctl = func(_ context.Context, args ...string) error {
		f.mu.Lock()
		f.calls = append(f.calls, strings.Join(args, " "))
		f.mu.Unlock()
		if strings.Join(args, " ") == "enable --now sax-k-server.service" {
			b, err := os.ReadFile(f.envFile(serverUnit))
			if err != nil {
				return err
			}
			_, v, _ := strings.Cut(strings.Split(string(b), "\n")[1], "=")
			serve(strings.Fields(v))
		}
		return nil
	}
	return f
}

func TestInitJoin(t *testing.T) {
	ip := agent.PrimaryIP()
	if ip == "" {
		t.Skip("no network")
	}
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skip(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	old := readyTimeout
	readyTimeout = 30 * time.Second
	t.Cleanup(func() { readyTimeout = old })

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	t.Cleanup(func() {
		cancel()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
		}
	})
	e, out, errOut := testEnv(t, "sxk")
	h := newFakeHost(t, ip, func(args []string) {
		se := e
		se.Listen = func(string) (net.Listener, error) { return net.Listen("tcp", net.JoinHostPort(ip, port)) }
		go func() { served <- Run(ctx, append([]string{"server"}, args...), se) }()
	})
	e.Host = h.Host
	if code := Run(ctx, []string{"init", "--port", port, "--token-ttl", "1h"}, e); code != 0 {
		t.Fatalf("init: %d %s", code, errOut.String())
	}
	url := "https://" + net.JoinHostPort(ip, port)
	if !strings.Contains(out.String(), "sxk cluster at "+url+", with this machine as node machine-1") {
		t.Fatalf("init said %q", out.String())
	}
	if strings.Join(h.calls, "; ") != "daemon-reload; enable --now sax-k-server.service; daemon-reload; enable --now sax-k-agent.service" {
		t.Errorf("systemctl %v", h.calls)
	}
	unit, _ := os.ReadFile(h.unitFile(agentUnit))
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/sax-k k agent $SAX_K_AGENT_ARGS") {
		t.Errorf("unit %s", unit)
	}
	env, _ := os.ReadFile(h.envFile(serverUnit))
	if !strings.Contains(string(env), "SAX_K_SERVER_ARGS=--listen 0.0.0.0:"+port+" --host "+ip+",machine-1 --advertise-address "+ip) {
		t.Errorf("server env %s", env)
	}
	if code := Run(ctx, []string{"init"}, e); code != 1 || !strings.Contains(errOut.String(), "already in a cluster") {
		t.Errorf("init again: %d", code)
	}

	// the join command init printed
	var joinArgs []string
	for _, line := range strings.Split(out.String(), "\n") {
		if _, cmd, ok := strings.Cut(line, "sudo sxk join "); ok {
			joinArgs = append([]string{"join"}, strings.Fields(cmd)...)
		}
	}
	if len(joinArgs) != 6 {
		t.Fatalf("join command in %q", out.String())
	}
	ne, nout, nerr := testEnv(t, "")
	nh := newFakeHost(t, ip, nil)
	ne.Host = nh.Host
	if code := Run(ctx, append(joinArgs, "--node-name", "n2"), ne); code != 0 {
		t.Fatalf("join: %d %s", code, nerr.String())
	}
	if !strings.Contains(nout.String(), "joined "+url+" as node n2") || strings.Join(nh.calls, "; ") != "daemon-reload; enable --now sax-k-agent.service" {
		t.Errorf("join: %q %v", nout.String(), nh.calls)
	}
	kc := filepath.Join(ne.DataDir, nodeKubeconfigFile)
	if env, _ := os.ReadFile(nh.envFile(agentUnit)); !strings.Contains(string(env), "--kubeconfig "+kc) {
		t.Errorf("agent env %s", env)
	}
	// the node's kubeconfig works, as the node
	conf, err := clientcmd.BuildConfigFromFlags("", kc)
	if err != nil {
		t.Fatal(err)
	}
	client := kubernetes.NewForConfigOrDie(conf)
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n2"}}
	if _, err := client.CoreV1().Nodes().Create(ctx, n, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if code := Run(ctx, append(joinArgs, "--node-name", "n3"), ne); code != 1 || !strings.Contains(nerr.String(), "already in a cluster") {
		t.Errorf("join again: %d", code)
	}

	// status, from either machine
	for _, env := range []Env{e, ne} {
		o := env.Out.(*syncBuffer)
		before := len(o.String())
		if code := Run(ctx, []string{"status"}, env); code != 0 {
			t.Fatalf("status: %d", code)
		}
		s := o.String()[before:]
		if !strings.Contains(s, "server:  "+url) || !strings.Contains(s, "n2 ") || !strings.Contains(s, "0 of 1 nodes ready") {
			t.Errorf("status %q", s)
		}
	}

	// tokens
	before := len(out.String())
	if code := Run(ctx, []string{"token", "create", "--ttl", "10m"}, e); code != 0 || !strings.Contains(out.String()[before:], "sxk join "+url+" --token ") {
		t.Fatalf("token create: %d %q", code, out.String()[before:])
	}
	before = len(out.String())
	if code := Run(ctx, []string{"token", "list"}, e); code != 0 || strings.Count(out.String()[before:], "\n") != 3 {
		t.Fatalf("token list: %q", out.String()[before:])
	}
	id := strings.Fields(strings.Split(out.String()[before:], "\n")[1])[0]
	if code := Run(ctx, []string{"token", "delete", id}, e); code != 0 {
		t.Fatalf("token delete: %s", errOut.String())
	}
	if code := Run(ctx, []string{"token", "delete", id}, e); code != 1 {
		t.Error("deleted twice")
	}
	// a wrong pin, and a token that is gone
	bad := append([]string(nil), joinArgs...)
	bad[len(bad)-1] = "sha256:" + strings.Repeat("0", 64)
	other, _, oerr := testEnv(t, "")
	other.Host = newFakeHost(t, ip, nil).Host
	if code := Run(ctx, bad, other); code != 1 || !strings.Contains(oerr.String(), "is it the right server?") {
		t.Errorf("wrong pin: %d %s", code, oerr.String())
	}
	gone := append([]string(nil), joinArgs...)
	gone[3] = "abcdef.0123456789abcdef"
	if code := Run(ctx, gone, other); code != 1 || !strings.Contains(oerr.String(), "invalid or has expired") {
		t.Errorf("bad token: %d %s", code, oerr.String())
	}
}

func TestClusterCommandErrors(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		args []string
		root bool
		ip   string
		code int
		want string
	}{
		{[]string{"init"}, false, "192.0.2.5", 1, "run it as root"},
		{[]string{"init", "--node-ip", "127.0.0.1"}, true, "", 2, "--node-ip"},
		{[]string{"init"}, true, "", 2, "--node-ip"},
		{[]string{"init", "--node-name", "Bad_Name"}, true, "192.0.2.5", 2, "--node-name"},
		{[]string{"init", "--port", "0"}, true, "192.0.2.5", 2, "--port"},
		{[]string{"join"}, true, "192.0.2.5", 2, "--ca-cert-hash"},
		{[]string{"join", "https://k.example.com:6443", "--token", "nope", "--ca-cert-hash", "sha256:00"}, true, "192.0.2.5", 2, "join token"},
		{[]string{"join", "https://k.example.com:6443", "--token", "abcdef.0123456789abcdef", "--ca-cert-hash", "sha256:00"}, false, "192.0.2.5", 1, "run it as root"},
		{[]string{"token"}, true, "", 2, "token create"},
		{[]string{"token", "nope"}, true, "", 2, "create, list or delete"},
		{[]string{"token", "delete"}, true, "", 2, "token delete ID"},
		{[]string{"token", "create"}, true, "", 1, "on the control plane"},
		{[]string{"status"}, true, "", 1, "not in a cluster here"},
	} {
		e, _, errOut := testEnv(t, "")
		h := newFakeHost(t, c.ip, nil)
		h.Root = func() bool { return c.root }
		e.Host = h.Host
		if code := Run(ctx, c.args, e); code != c.code || !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%v: %d %q", c.args, code, errOut.String())
		}
	}
	e, _, errOut := testEnv(t, "")
	h := newFakeHost(t, "192.0.2.5", nil)
	h.Executable = "relative/sax-k"
	e.Host = h.Host
	if code := Run(ctx, []string{"init"}, e); code != 1 || !strings.Contains(errOut.String(), "must be absolute") {
		t.Errorf("relative binary: %d %q", code, errOut.String())
	}
	if err := h.install(ctx, serverUnit, "server", "d", []string{"a b"}); err == nil {
		t.Error("an argument with a space")
	}
}
