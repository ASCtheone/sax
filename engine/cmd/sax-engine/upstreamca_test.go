package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asc/sax/engine/egress"
)

func TestUpstreamRoots(t *testing.T) {
	if p, err := upstreamRoots(""); p != nil || err != nil {
		t.Fatalf("no file: %v %v", p, err)
	}
	dir := t.TempDir()
	ca, err := egress.NewCA("t")
	if err != nil {
		t.Fatal(err)
	}
	good, bad := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "bad.pem")
	os.WriteFile(good, ca.PEM(), 0o644)
	os.WriteFile(bad, []byte("nope"), 0o644)
	if p, err := upstreamRoots(good); p == nil || err != nil {
		t.Fatalf("good: %v", err)
	}
	for _, f := range []string{bad, filepath.Join(dir, "none")} {
		if _, err := upstreamRoots(f); err == nil {
			t.Errorf("%s accepted", f)
		}
	}
}
