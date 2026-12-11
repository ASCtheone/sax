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
