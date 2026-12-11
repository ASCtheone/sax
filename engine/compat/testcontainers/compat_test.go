// Package compat runs testcontainers-go against whatever DOCKER_HOST
// names: in CI, sax-engine. It is its own module so the engine does not
// depend on testcontainers.
package compat

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestRedisPing(t *testing.T) {
	ctx := context.Background()
	c, err := testcontainers.Run(ctx, "redis:7-alpine",
		testcontainers.WithExposedPorts("6379/tcp"),
		testcontainers.WithWaitStrategy(wait.ForLog("Ready to accept connections").WithStartupTimeout(2*time.Minute)),
	)
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := c.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", ep, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte("PING\r\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "+PONG" {
		t.Fatalf("PING = %q %v", line, err)
	}
}

func TestExecCopyLogs(t *testing.T) {
	ctx := context.Background()
	c, err := testcontainers.Run(ctx, "alpine:3.22",
		testcontainers.WithCmd("sh", "-c", "echo started; sleep 300"),
		testcontainers.WithWaitStrategy(wait.ForLog("started")),
	)
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CopyToContainer(ctx, []byte("hello"), "/tmp/f", 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, err := c.Exec(ctx, []string{"cat", "/tmp/f"})
	if err != nil || code != 0 {
		t.Fatalf("exec = %d %v", code, err)
	}
	b, _ := io.ReadAll(out)
	if !strings.Contains(string(b), "hello") {
		t.Fatalf("exec output %q", b)
	}
	rc, err := c.CopyFileFromContainer(ctx, "/tmp/f")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "hello" {
		t.Fatalf("copied back %q", got)
	}
	logs, err := c.Logs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := io.ReadAll(logs)
	if !strings.Contains(string(lb), "started") {
		t.Fatalf("logs %q", lb)
	}
}

func TestNetworkAlias(t *testing.T) {
	ctx := context.Background()
	nw, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcontainers.CleanupNetwork(t, nw)
	srv, err := testcontainers.Run(ctx, "alpine:3.22",
		testcontainers.WithCmd("sleep", "300"),
		network.WithNetwork([]string{"srv"}, nw),
	)
	testcontainers.CleanupContainer(t, srv)
	if err != nil {
		t.Fatal(err)
	}
	cli, err := testcontainers.Run(ctx, "alpine:3.22",
		testcontainers.WithCmd("sleep", "300"),
		network.WithNetwork(nil, nw),
	)
	testcontainers.CleanupContainer(t, cli)
	if err != nil {
		t.Fatal(err)
	}
	if code, out, err := cli.Exec(ctx, []string{"ping", "-c1", "-W3", "srv"}); err != nil || code != 0 {
		b, _ := io.ReadAll(out)
		t.Fatalf("ping srv = %d %v %s", code, err, b)
	}
}
