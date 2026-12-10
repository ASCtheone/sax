package machine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestFindAssetsFromAssetsDir(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"vmlinux", "initrd.gz", "rootfs.erofs", "sax-machine"} {
		touch(t, filepath.Join(dir, f))
	}
	env := map[string]string{"SAX_MACHINE_ASSETS": dir}
	a, err := FindAssets(func(k string) string { return env[k] }, "/nowhere/sax")
	if err != nil {
		t.Fatal(err)
	}
	if a.Helper != filepath.Join(dir, "sax-machine") || a.Image != filepath.Join(dir, "rootfs.erofs") {
		t.Fatalf("assets = %+v", a)
	}
}

func TestFindAssetsHelperOverrideAndSibling(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"vmlinux", "initrd.gz", "rootfs.erofs"} {
		touch(t, filepath.Join(dir, f))
	}
	bin := t.TempDir()
	touch(t, filepath.Join(bin, "sax-machine"))
	env := map[string]string{"SAX_MACHINE_ASSETS": dir}
	a, err := FindAssets(func(k string) string { return env[k] }, filepath.Join(bin, "sax"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Helper != filepath.Join(bin, "sax-machine") {
		t.Fatalf("helper next to sax not found: %+v", a)
	}
	other := filepath.Join(t.TempDir(), "custom-helper")
	touch(t, other)
	env["SAX_MACHINE_BIN"] = other
	a, err = FindAssets(func(k string) string { return env[k] }, filepath.Join(bin, "sax"))
	if err != nil || a.Helper != other {
		t.Fatalf("SAX_MACHINE_BIN ignored: %+v %v", a, err)
	}
}

func TestFindAssetsReportsWhatIsMissing(t *testing.T) {
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "vmlinux"))
	env := map[string]string{"SAX_MACHINE_ASSETS": dir, "PATH": ""}
	_, err := FindAssets(func(k string) string { return env[k] }, "/nowhere/sax")
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"initrd.gz", "rootfs.erofs", "sax-machine", "install-dev.sh"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}

func TestFindBuildHelper(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{"SAX_MACHINE_ASSETS": dir}
	getenv := func(k string) string { return env[k] }
	if _, err := FindBuildHelper(getenv, filepath.Join(t.TempDir(), "sax")); err == nil {
		t.Fatal("found a missing helper")
	}
	touch(t, filepath.Join(dir, "sax-build"))
	if p, err := FindBuildHelper(getenv, "/x/sax"); err != nil || p != filepath.Join(dir, "sax-build") {
		t.Fatalf("assets dir = %q %v", p, err)
	}
	other := filepath.Join(t.TempDir(), "sb")
	touch(t, other)
	env["SAX_BUILD_BIN"] = other
	if p, _ := FindBuildHelper(getenv, "/x/sax"); p != other {
		t.Fatalf("env override = %q", p)
	}
}
