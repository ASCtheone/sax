package machine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// guestServer serves files and counts the downloads.
func guestServer(t *testing.T, files map[string][]byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[filepath.Base(r.URL.Path)]
		if !ok || !strings.HasPrefix(r.URL.Path, "/guest-v9/") {
			http.NotFound(w, r)
			return
		}
		n.Add(1)
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestEnsureGuestDownloadsAndVerifies(t *testing.T) {
	kernel, rootfs := []byte("kernel"), []byte("rootfs")
	srv, n := guestServer(t, map[string][]byte{"vmlinux": kernel, "rootfs.erofs": rootfs})
	dir := t.TempDir()
	env := map[string]string{"SAX_MACHINE_ASSETS": dir, "SAX_GUEST_URL": srv.URL}
	getenv := func(k string) string { return env[k] }
	pin := GuestPin{Tag: "guest-v9", SHA256: map[string]string{"vmlinux": hexSum(kernel), "rootfs.erofs": hexSum(rootfs)}}
	var out bytes.Buffer
	if err := ensureGuest(context.Background(), getenv, pin, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "rootfs.erofs")); string(b) != "rootfs" || n.Load() != 2 {
		t.Fatalf("%q, %d downloads", b, n.Load())
	}
	if !strings.Contains(out.String(), "guest-v9") {
		t.Errorf("progress %q", out.String())
	}
	// verified and stamped: nothing to do the next time
	if err := ensureGuest(context.Background(), getenv, pin, &out); err != nil || n.Load() != 2 {
		t.Fatalf("again: %v, %d downloads", err, n.Load())
	}
	// a new pin (a newer sax) replaces what sax downloaded
	kernel2 := []byte("kernel2")
	srv2, n2 := guestServer(t, map[string][]byte{"vmlinux": kernel2, "rootfs.erofs": rootfs})
	env["SAX_GUEST_URL"] = srv2.URL
	pin.SHA256 = map[string]string{"vmlinux": hexSum(kernel2), "rootfs.erofs": hexSum(rootfs)}
	if err := ensureGuest(context.Background(), getenv, pin, &out); err != nil || n2.Load() != 1 {
		t.Fatalf("new pin: %v, %d downloads", err, n2.Load())
	}
}

func TestEnsureGuestRefusesBadHash(t *testing.T) {
	srv, _ := guestServer(t, map[string][]byte{"vmlinux": []byte("evil"), "rootfs.erofs": []byte("r")})
	dir := t.TempDir()
	env := map[string]string{"SAX_MACHINE_ASSETS": dir, "SAX_GUEST_URL": srv.URL}
	pin := GuestPin{Tag: "guest-v9", SHA256: map[string]string{"vmlinux": hexSum([]byte("kernel")), "rootfs.erofs": hexSum([]byte("r"))}}
	err := ensureGuest(context.Background(), func(k string) string { return env[k] }, pin, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "vmlinux")); !os.IsNotExist(err) {
		t.Error("a file that failed its check was kept")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.part*")); len(left) != 0 {
		t.Errorf("leftovers %v", left)
	}
}

// Files sax didn't download (machine/install-dev.sh) are never replaced.
func TestEnsureGuestKeepsDevFiles(t *testing.T) {
	srv, n := guestServer(t, map[string][]byte{})
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "vmlinux"))
	touch(t, filepath.Join(dir, "rootfs.erofs"))
	env := map[string]string{"SAX_MACHINE_ASSETS": dir, "SAX_GUEST_URL": srv.URL}
	pin := GuestPin{Tag: "guest-v9", SHA256: map[string]string{"vmlinux": hexSum([]byte("k")), "rootfs.erofs": hexSum([]byte("r"))}}
	if err := ensureGuest(context.Background(), func(k string) string { return env[k] }, pin, &bytes.Buffer{}); err != nil || n.Load() != 0 {
		t.Fatalf("%v, %d downloads", err, n.Load())
	}
}

func TestEnsureGuestWithoutPin(t *testing.T) {
	env := map[string]string{"SAX_MACHINE_ASSETS": t.TempDir()}
	if err := ensureGuest(context.Background(), func(k string) string { return env[k] }, GuestPin{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("no pin: nothing to download, FindAssets reports what is missing: %v", err)
	}
}

func TestEnsureGuestOnlyOnAppleSilicon(t *testing.T) {
	env := map[string]string{"SAX_MACHINE_ASSETS": t.TempDir(), "SAX_GUEST_URL": "http://127.0.0.1:1"}
	getenv := func(k string) string { return env[k] }
	for _, p := range [][2]string{{"linux", "arm64"}, {"darwin", "amd64"}} {
		restore := OverrideOS(p[0])
		oldArch := goarch
		goarch = p[1]
		err := EnsureGuest(context.Background(), getenv, &bytes.Buffer{})
		restore()
		goarch = oldArch
		if err != nil {
			t.Errorf("%s/%s: %v", p[0], p[1], err)
		}
	}
}

// An interrupted swap (no new stamp yet) is downloaded again, not taken
// for a dev install; stale partial files are cleared.
func TestEnsureGuestAfterInterruptedSwap(t *testing.T) {
	kernel := []byte("kernel")
	srv, n := guestServer(t, map[string][]byte{"vmlinux": kernel})
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "vmlinux"))
	if err := os.WriteFile(filepath.Join(dir, "vmlinux"+stampSuffix), []byte(stampReplacing+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(dir, "vmlinux.part123"))
	env := map[string]string{"SAX_MACHINE_ASSETS": dir, "SAX_GUEST_URL": srv.URL}
	pin := GuestPin{Tag: "guest-v9", SHA256: map[string]string{"vmlinux": hexSum(kernel)}}
	if err := ensureGuest(context.Background(), func(k string) string { return env[k] }, pin, &bytes.Buffer{}); err != nil || n.Load() != 1 {
		t.Fatalf("%v, %d downloads", err, n.Load())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.part*")); len(left) != 0 {
		t.Errorf("leftovers %v", left)
	}
}

func TestEnsureGuestCancelled(t *testing.T) {
	srv, _ := guestServer(t, map[string][]byte{"vmlinux": []byte("k")})
	env := map[string]string{"SAX_MACHINE_ASSETS": t.TempDir(), "SAX_GUEST_URL": srv.URL}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pin := GuestPin{Tag: "guest-v9", SHA256: map[string]string{"vmlinux": hexSum([]byte("k"))}}
	if err := ensureGuest(ctx, func(k string) string { return env[k] }, pin, &bytes.Buffer{}); err == nil {
		t.Error("a cancelled download succeeded")
	}
}
