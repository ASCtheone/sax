package containerd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSweepViews(t *testing.T) {
	old := viewDir
	viewDir = filepath.Join(t.TempDir(), "cfs")
	t.Cleanup(func() { viewDir = old })
	if err := SweepViews(); err != nil { // nothing yet
		t.Fatal(err)
	}
	for _, d := range []string{"a1", "b2"} {
		if err := os.MkdirAll(filepath.Join(viewDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := SweepViews(); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(viewDir); len(left) != 0 {
		t.Fatalf("left = %v", left)
	}
}
