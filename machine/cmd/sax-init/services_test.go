//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeService(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func logOf(dir, name string) string {
	b, _ := os.ReadFile(filepath.Join(dir, name+".log"))
	return string(b)
}

func TestSupervisor(t *testing.T) {
	dir := t.TempDir()
	s := newSupervisor(dir)
	s.scan, s.restart = 20*time.Millisecond, 20*time.Millisecond
	s.start = func(c *exec.Cmd) error { return c.Start() }
	s.done = func(*exec.Cmd) {}
	// one that runs and stays, one that exits (and is restarted), and
	// files that are no service
	writeService(t, dir, "stay", `{"argv":["/bin/sh","-c","echo up $X; exec sleep 60"],"env":["X=1"]}`)
	writeService(t, dir, "blink", `{"argv":["/bin/sh","-c","echo blink"]}`)
	writeService(t, dir, "bad", `{"argv":["relative"]}`)
	writeService(t, dir, "broken", `{`)
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { s.run(stop); close(done) }()
	waitFor(t, "stay up", func() bool { return strings.Contains(logOf(dir, "stay"), "up 1") })
	waitFor(t, "blink restarted", func() bool { return strings.Count(logOf(dir, "blink"), "blink") >= 2 })
	s.mu.Lock()
	n := len(s.running)
	s.mu.Unlock()
	if n != 2 {
		t.Fatalf("%d running", n)
	}
	// a changed file restarts the service with it
	writeService(t, dir, "stay", `{"argv":["/bin/sh","-c","echo up $X; exec sleep 60"],"env":["X=2"]}`)
	waitFor(t, "stay restarted", func() bool { return strings.Contains(logOf(dir, "stay"), "up 2") })
	// a removed one stops
	_ = os.Remove(filepath.Join(dir, "blink.json"))
	waitFor(t, "blink stopped", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, ok := s.running["blink"]
		return !ok
	})
	close(stop)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("run did not stop")
	}
}
