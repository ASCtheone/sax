package volumes

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestXattrRoundTrip(t *testing.T) {
	s := testStore(t)
	src := newVolume(t, s, "src")
	f := filepath.Join(src, "f")
	must(t, os.WriteFile(f, []byte("x"), 0o644))
	if err := unix.Setxattr(f, "user.sax", []byte("kept"), 0); err != nil {
		t.Skipf("no user xattrs here: %v", err)
	}
	archive := export(t, s, "src", true)
	dst := newVolume(t, s, "dst")
	if _, err := importInto(s, "dst", bytes.NewReader(archive), false); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	n, err := unix.Getxattr(filepath.Join(dst, "f"), "user.sax", buf)
	if err != nil || string(buf[:n]) != "kept" {
		t.Fatalf("xattr = %q, %v", buf[:n], err)
	}
}
