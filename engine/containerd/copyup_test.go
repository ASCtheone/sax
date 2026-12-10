package containerd

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/asc/sax/engine/containers"
)

func TestCopyInto(t *testing.T) {
	root, vol, empty := t.TempDir(), t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "data", "sub"), 0o750))
	must(os.WriteFile(filepath.Join(root, "data", "sub", "f"), []byte("x"), 0o640))
	must(os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o644))
	outside := t.TempDir()
	must(os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600))
	must(os.Symlink(outside, filepath.Join(root, "escape"))) // absolute: must resolve inside root
	err := copyInto(root, []containers.MountSpec{
		{Destination: "/data", Source: vol},
		{Destination: "/file", Source: empty},    // not a directory: skipped
		{Destination: "/missing", Source: empty}, // absent: skipped
		{Destination: "/escape", Source: empty},
	})
	must(err)
	if b, err := os.ReadFile(filepath.Join(vol, "sub", "f")); err != nil || string(b) != "x" {
		t.Fatalf("copied = %q %v", b, err)
	}
	if fi, _ := os.Stat(vol); fi.Mode().Perm() != 0o750 {
		t.Fatalf("volume mode = %v", fi.Mode())
	}
	if !emptyDir(empty) {
		t.Fatal("a symlink in the image reached outside its root")
	}
	if emptyDir(vol) || emptyDir(filepath.Join(root, "nope")) {
		t.Fatal("emptyDir")
	}
}

func TestKeyedMutex(t *testing.T) {
	var k keyedMutex
	var mu sync.Mutex
	inside, maxInside := 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := k.lock("v")
			mu.Lock()
			inside++
			maxInside = max(maxInside, inside)
			mu.Unlock()
			mu.Lock()
			inside--
			mu.Unlock()
			unlock()
		}()
	}
	wg.Wait()
	other := k.lock("w") // another key does not wait
	other()
	if maxInside != 1 || len(k.locks) != 0 {
		t.Fatalf("max inside = %d, locks left = %d", maxInside, len(k.locks))
	}
}
