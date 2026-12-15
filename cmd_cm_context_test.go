//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/internal/machine"
)

func TestCMContext(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	root, cfg := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "default"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := runCMContext(root, cfg, nil, &out); code != 0 {
		t.Fatalf("use: %d %s", code, out.String())
	}
	if cur, _ := machine.CurrentDockerContext(cfg); cur != "sax" {
		t.Fatalf("current = %q", cur)
	}
	out.Reset()
	if code := runCMContext(root, cfg, []string{"ls"}, &out); code != 0 {
		t.Fatal(code)
	}
	if !strings.Contains(out.String(), "sax *") || !strings.Contains(out.String(), filepath.Join(root, "default", "docker.sock")) {
		t.Fatalf("ls = %s", out.String())
	}
	if code := runCMContext(root, cfg, []string{"nope"}, &out); code != 1 {
		t.Fatalf("missing machine = %d", code)
	}
	if code := runCMContext(root, cfg, []string{"default"}, &out); code != 0 {
		t.Fatal(code)
	}
	if cur, _ := machine.CurrentDockerContext(cfg); cur != "" {
		t.Fatalf("current after default = %q", cur)
	}
	if code := runCMContext(root, cfg, []string{"rm"}, &out); code != 0 {
		t.Fatal(code)
	}
	if l, _ := machine.ListDockerContexts(cfg); len(l) != 0 {
		t.Fatalf("after rm: %+v", l)
	}
	if code := runCMContext(root, cfg, []string{"a", "b"}, &out); code != 2 {
		t.Fatalf("extra args = %d", code)
	}
}

func TestCMContextLink(t *testing.T) {
	root, sys := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "default"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := systemDockerSock
	systemDockerSock = filepath.Join(sys, "docker.sock")
	t.Cleanup(func() { systemDockerSock = old })
	sock := filepath.Join(root, "default", "docker.sock")
	var calls int
	link := func(target, l string) error {
		calls++
		_ = os.Remove(l)
		return os.Symlink(target, l)
	}
	var out bytes.Buffer
	if code := cmContextLink(root, nil, &out, link); code != 0 || calls != 1 {
		t.Fatalf("link: %d calls=%d", code, calls)
	}
	if got, _ := os.Readlink(systemDockerSock); got != sock {
		t.Fatalf("link -> %q", got)
	}
	if code := cmContextLink(root, nil, &out, link); code != 0 || calls != 1 {
		t.Fatalf("relink: %d calls=%d", code, calls)
	}
	_ = os.Remove(systemDockerSock)
	if err := os.Symlink("/other/docker.sock", systemDockerSock); err != nil {
		t.Fatal(err)
	}
	if code := cmContextLink(root, nil, &out, link); code != 1 || calls != 1 {
		t.Fatalf("foreign link replaced without --force: %d", code)
	}
	if code := cmContextLink(root, []string{"--force"}, &out, link); code != 0 || calls != 2 {
		t.Fatalf("--force: %d", code)
	}
	_ = os.Remove(systemDockerSock)
	if err := os.WriteFile(systemDockerSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := cmContextLink(root, []string{"--force"}, &out, link); code != 1 || calls != 2 {
		t.Fatalf("real socket file touched: %d", code)
	}
	if code := cmContextLink(root, []string{"nope"}, &out, link); code != 1 {
		t.Fatalf("missing machine: %d", code)
	}
}
