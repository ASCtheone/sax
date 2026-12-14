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

// A pkg or Homebrew install: bin/sax, libexec/sax/sax-machine and
// share/sax/machine/initrd.gz under one prefix.
func TestFindAssetsPackagedLayout(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"vmlinux", "rootfs.erofs"} {
		touch(t, filepath.Join(dir, f))
	}
	prefix := t.TempDir()
	touch(t, filepath.Join(prefix, "libexec", "sax", "sax-machine"))
	touch(t, filepath.Join(prefix, "libexec", "sax", "sax-build"))
	touch(t, filepath.Join(prefix, "share", "sax", "machine", "initrd.gz"))
	env := map[string]string{"SAX_MACHINE_ASSETS": dir}
	getenv := func(k string) string { return env[k] }
	exe := filepath.Join(prefix, "bin", "sax")
	a, err := FindAssets(getenv, exe)
	if err != nil {
		t.Fatal(err)
	}
	if a.Helper != filepath.Join(prefix, "libexec", "sax", "sax-machine") ||
		a.Initrd != filepath.Join(prefix, "share", "sax", "machine", "initrd.gz") {
		t.Fatalf("assets = %+v", a)
	}
	if b, err := FindBuildHelper(getenv, exe); err != nil || b != filepath.Join(prefix, "libexec", "sax", "sax-build") {
		t.Fatalf("build helper %q %v", b, err)
	}
	// the package's own files win over an old install-dev.sh's: the
	// initrd carries the engine of this sax
	touch(t, filepath.Join(dir, "initrd.gz"))
	touch(t, filepath.Join(dir, "sax-machine"))
	if a, _ := FindAssets(getenv, exe); a.Initrd != filepath.Join(prefix, "share", "sax", "machine", "initrd.gz") ||
		a.Helper != filepath.Join(prefix, "libexec", "sax", "sax-machine") {
		t.Fatalf("stale dev files won: %+v", a)
	}
	// a sax that isn't packaged (a checkout's) uses the assets dir
	if a, _ := FindAssets(getenv, filepath.Join(t.TempDir(), "sax")); a.Initrd != filepath.Join(dir, "initrd.gz") {
		t.Fatalf("dev sax: %+v", a)
	}
}

// Homebrew links bin/sax to its keg: the keg's libexec is the one.
func TestFindAssetsThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"vmlinux", "initrd.gz", "rootfs.erofs"} {
		touch(t, filepath.Join(dir, f))
	}
	keg := t.TempDir()
	touch(t, filepath.Join(keg, "bin", "sax"))
	touch(t, filepath.Join(keg, "libexec", "sax", "sax-machine"))
	linkDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(linkDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, "bin", "sax")
	if err := os.Symlink(filepath.Join(keg, "bin", "sax"), link); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"SAX_MACHINE_ASSETS": dir}
	a, err := FindAssets(func(k string) string { return env[k] }, link)
	want, _ := filepath.EvalSymlinks(filepath.Join(keg, "libexec", "sax", "sax-machine"))
	if err != nil || a.Helper != want {
		t.Fatalf("%+v %v, want %s", a, err, want)
	}
}

// Without a path to sax nothing is looked up relative to the working dir.
func TestFindAssetsWithoutExe(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	touch(t, filepath.Join(cwd, "sax-machine"))
	touch(t, filepath.Join(cwd, "..", "libexec", "sax", "sax-machine"))
	t.Chdir(cwd)
	env := map[string]string{"SAX_MACHINE_ASSETS": dir}
	a, _ := FindAssets(func(k string) string { return env[k] }, "")
	if a.Helper != "" {
		t.Errorf("helper found relative to the working dir: %s", a.Helper)
	}
}
