//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The initrd's binaries go into the image's root: the engine, and saxvm's
// shim and agent (in a directory the image may not have).
func TestCarryIntoRoot(t *testing.T) {
	src, root := t.TempDir(), t.TempDir()
	for _, n := range []string{"init", "engine", "shim"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files := []carry{
		{from: filepath.Join(src, "init"), to: "/sbin/sax-init", required: true},
		{from: filepath.Join(src, "engine"), to: "/usr/local/bin/sax-engine"},
		{from: filepath.Join(src, "shim"), to: "/usr/local/libexec/sax/saxvm-agent"},
		{from: filepath.Join(src, "missing"), to: "/usr/local/bin/missing"},
	}
	if err := carryIntoRoot(root, files); err != nil {
		t.Fatal(err)
	}
	for _, f := range files[:3] {
		fi, err := os.Stat(filepath.Join(root, f.to))
		if err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v %v", f.to, fi, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "/usr/local/bin/missing")); err == nil {
		t.Error("an optional file that isn't there was created")
	}
	files[3].required = true
	if err := carryIntoRoot(root, files); err == nil {
		t.Error("a missing required file was skipped")
	}
}
