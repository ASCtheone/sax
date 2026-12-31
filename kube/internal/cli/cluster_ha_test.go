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
	"github.com/asc/sax/kube/internal/pki"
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
// ip:port, until the test ends or stop.
func serveOn(t *testing.T, ctx context.Context, e *Env, ip, port string) (h *fakeHost, stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	served := make(chan int, 1)
	stop = func() {
		cancel()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
		}
	}
	t.Cleanup(stop)
	h = newFakeHost(t, ip, func(args []string) {
		se := *e
		se.Listen = func(string) (net.Listener, error) { return net.Listen("tcp", net.JoinHostPort(ip, port)) }
		go func() { served <- Run(ctx, append([]string{"server"}, args...), se) }()
	})
	e.Host = h.Host
	return h, stop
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
	old, oldEvery := readyTimeout, apiServiceEvery
	readyTimeout, apiServiceEvery = 30*time.Second, 100*time.Millisecond
	t.Cleanup(func() { readyTimeout, apiServiceEvery = old, oldEvery })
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
	nh, _ := serveOn(t, ctx, &ne, ip, port2)
	if code := Run(ctx, append(joinArgs, "--node-name", "m2", "--port", port2, "--agent-args", "--wireguard=userspace"), ne); code != 0 {
		t.Fatalf("join --control-plane: %d %s", code, nerr.String())
	}
	if env, _ := os.ReadFile(nh.envFile(agentUnit)); !strings.Contains(string(env), "--wireguard=userspace") {
		t.Errorf("agent env %s", env)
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
	sa1, _ := os.ReadFile(filepath.Join(e.DataDir, "pki", pki.SAKey))
	sa2, _ := os.ReadFile(filepath.Join(ne.DataDir, "pki", pki.SAKey))
	if len(sa1) == 0 || string(sa1) != string(sa2) {
		t.Fatal("the servers have different service-account keys")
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

// Three servers: one stops, and the cluster carries on through the
// others, for this machine's kubectl too; then it is removed.
func TestControlPlaneFailover(t *testing.T) {
	ip := agent.PrimaryIP()
	if ip == "" {
		t.Skip("no network")
	}
	old, oldEvery := readyTimeout, apiServiceEvery
	readyTimeout, apiServiceEvery = 30*time.Second, 100*time.Millisecond
	t.Cleanup(func() { readyTimeout, apiServiceEvery = old, oldEvery })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	e, out, errOut := testEnv(t, "sxk")
	port1 := freePort(t, ip)
	_, stop1 := serveOn(t, ctx, &e, ip, port1)
	if code := Run(ctx, []string{"init", "--port", port1}, e); code != 0 {
		t.Fatalf("init: %d %s", code, errOut.String())
	}
	before := len(out.String())
	Run(ctx, []string{"token", "create", "--control-plane"}, e)
	joinArgs := strings.Fields(strings.TrimPrefix(strings.TrimSpace(out.String()[before:]), "sxk "))
	var envs []Env
	for _, name := range []string{"m2", "m3"} {
		ne, _, nerr := testEnv(t, "sxk")
		port := freePort(t, ip)
		serveOn(t, ctx, &ne, ip, port)
		if code := Run(ctx, append(joinArgs, "--node-name", name, "--port", port), ne); code != 0 {
			t.Fatalf("join %s: %d %s", name, code, nerr.String())
		}
		envs = append(envs, ne)
	}
	members := func(env Env) string {
		o := env.Out.(*syncBuffer)
		before := len(o.String())
		if code := Run(ctx, []string{"members"}, env); code != 0 {
			t.Fatalf("members: %d %s", code, env.ErrOut.(*syncBuffer).String())
		}
		return o.String()[before:]
	}
	list := members(e)
	if strings.Count(list, "\n") != 4 || strings.Count(list, "leader") != 1 {
		t.Fatalf("members = %q", list)
	}
	// this machine's server list has all three, for its kubectl
	eventually(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(e.DataDir, "servers"))
		return strings.Count(string(b), "\n") == 3
	})
	id1 := ""
	for _, l := range strings.Split(list, "\n") {
		if strings.Contains(l, ":"+port1) {
			id1 = strings.Fields(l)[0]
		}
	}
	stop1()
	// kubectl on the stopped server's machine goes through another
	before = len(out.String())
	if code := Run(ctx, []string{"create", "configmap", "after", "--from-literal=k=v"}, e); code != 0 {
		t.Fatalf("kubectl with its server down: %d %s", code, errOut.String())
	}
	if !strings.Contains(out.String()[before:], "configmap/after created") {
		t.Fatalf("kubectl said %q", out.String()[before:])
	}
	// remove it for good
	if code := Run(ctx, []string{"members", "remove", id1}, envs[0]); code != 0 {
		t.Fatalf("members remove: %d %s", code, envs[0].ErrOut.(*syncBuffer).String())
	}
	eventually(t, func() bool { // the other server applies it in a moment
		list := members(envs[1])
		return strings.Count(list, "\n") == 3 && !strings.Contains(list, ":"+port1)
	})
	for _, bad := range [][]string{{"members", "remove", id1}, {"members", "remove", "zz"}, {"members", "remove"}} {
		if code := Run(ctx, bad, envs[1]); code == 0 {
			t.Errorf("%v: no error", bad)
		}
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("not in time")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
