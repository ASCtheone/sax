package cli

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/kube/internal/apiserver"
)

func testEnv(prog string) (Env, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return Env{
		Build:  apiserver.Build{Version: "v1.23.0"},
		Getenv: func(k string) string { return map[string]string{ProgEnv: prog}[k] },
		Out:    &out, ErrOut: &errOut,
		Listen: func(string) (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") },
	}, &out, &errOut
}

func TestVersionAndHelp(t *testing.T) {
	e, out, _ := testEnv("sxk")
	if code := Run(context.Background(), []string{"version"}, e); code != 0 || out.String() != "sxk v1.23.0 (Kubernetes API 1.32)\n" {
		t.Fatalf("version: %d %q", code, out.String())
	}
	e, out, _ = testEnv("sax k")
	if code := Run(context.Background(), []string{"v"}, e); code != 0 || !strings.HasPrefix(out.String(), "sax k v1.23.0") {
		t.Fatalf("v: %d %q", code, out.String())
	}
	e, out, _ = testEnv("sxk")
	if code := Run(context.Background(), []string{"help"}, e); code != 0 || !strings.Contains(out.String(), "usage: sxk version") ||
		!strings.Contains(out.String(), "sxk server [--listen ADDR]") || !strings.Contains(out.String(), "sxk is short for sax k.") {
		t.Fatalf("help: %d %q", code, out.String())
	}
	e, out, _ = testEnv("")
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
		{[]string{"agent"}, 1, "sxk agent: the node agent comes in milestone k1"},
		{[]string{"server", "--nope"}, 2, "sxk server: flag provided but not defined"},
		{[]string{"server", "extra"}, 2, `unexpected argument "extra"`},
	}
	for _, c := range cases {
		e, _, errOut := testEnv("sxk")
		if code := Run(context.Background(), c.args, e); code != c.code || !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%v: %d %q", c.args, code, errOut.String())
		}
	}
	e, _, errOut := testEnv("sxk")
	e.Listen = func(string) (net.Listener, error) { return nil, errors.New("address in use") }
	if code := Run(context.Background(), []string{"server"}, e); code != 1 || !strings.Contains(errOut.String(), "sxk server: address in use") {
		t.Fatalf("listen: %d %q", code, errOut.String())
	}
}

func TestServer(t *testing.T) {
	e, _, errOut := testEnv("sxk")
	addr := make(chan string, 1)
	e.Listen = func(a string) (net.Listener, error) {
		if a != "10.0.0.1:7443" {
			t.Errorf("listen %q", a)
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			addr <- l.Addr().String()
		}
		return l, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"server", "--listen", "10.0.0.1:7443"}, e) }()
	resp, err := http.Get("http://" + <-addr + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	resp.Body.Close()
	cancel()
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(errOut.String(), "listening on http://127.0.0.1:") {
			t.Fatalf("code %d %q", code, errOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}
