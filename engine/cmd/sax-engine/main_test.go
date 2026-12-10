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

func TestHostResolvConf(t *testing.T) {
	d := t.TempDir()
	stub, real := filepath.Join(d, "stub"), filepath.Join(d, "real")
	_ = os.WriteFile(stub, []byte("nameserver 127.0.0.53\n"), 0o644)
	_ = os.WriteFile(real, []byte("nameserver 10.0.0.2\n"), 0o644)
	if got := string(hostResolvConf(stub, real)); got != "nameserver 10.0.0.2\n" {
		t.Fatalf("stub fallback = %q", got)
	}
	if got := string(hostResolvConf(real, stub)); got != "nameserver 10.0.0.2\n" {
		t.Fatalf("primary = %q", got)
	}
	if got := string(hostResolvConf(stub, filepath.Join(d, "missing"))); got != "nameserver 127.0.0.53\n" {
		t.Fatalf("no alternative = %q", got)
	}
}
