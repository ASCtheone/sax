package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEngineIDIsStable(t *testing.T) {
	root := t.TempDir()
	a, err := engineID(root)
	if err != nil || len(a) != 32 {
		t.Fatalf("engineID = %q %v", a, err)
	}
	b, err := engineID(root)
	if err != nil || b != a {
		t.Fatalf("second engineID = %q %v, want %q", b, err, a)
	}
}

func TestListenUnix(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "saxeng")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "sub", "engine.sock")
	ln, err := listenUnix(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode = %v %v", fi.Mode().Perm(), err)
	}
	ln.Close()
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenUnix(p); err == nil {
		t.Fatal("regular file at socket path was replaced")
	}
}
