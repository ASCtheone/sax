//go:build darwin

package main

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteStatusIsAtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	st := status{PID: 42, BootMS: 300, Agent: "/x/agent.sock", Sockets: map[string]string{"containerd": "/x/c.sock"}}
	if err := writeStatus(dir, st); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, statusFile)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var got status
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.PID != 42 || got.Sockets["containerd"] != "/x/c.sock" {
		t.Fatalf("status = %+v", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("leftover temp files: %v", entries)
	}
	removeStatus(dir)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("status not removed: %v", err)
	}
}

// echoExec is a fake guest exec service: it echoes whatever it gets.
func echoExec() (net.Conn, error) {
	a, b := net.Pipe()
	go func() { defer b.Close(); _, _ = io.Copy(b, b) }()
	return a, nil
}

func TestServeAgentRelaysToExec(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), agentSock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { serveAgent(ln, echoExec, log.New(io.Discard, "", 0)); close(done) }()

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ping" {
		t.Fatalf("relay returned %q", buf)
	}
	c.Close()
	ln.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveAgent did not return after the listener closed")
	}
}

func TestAttachNeedsState(t *testing.T) {
	if code := attachMain(nil); code != 2 {
		t.Fatalf("attachMain without -state = %d, want 2", code)
	}
}

func TestAttachFailsWhenNotRunning(t *testing.T) {
	if code := attachMain([]string{"-state", t.TempDir(), "--", "true"}); code == 0 {
		t.Fatal("attach to a stopped machine succeeded")
	}
}
