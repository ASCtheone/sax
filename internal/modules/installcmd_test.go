package modules

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func moduleArchive(t *testing.T, name, version string) []byte {
	return makeTarGz(t, []tarEntry{
		{name: "bin/", typ: tar.TypeDir, mode: 0o755},
		{name: "bin/" + BinaryName(name), body: "#!/bin/sh\necho " + version + "\n", mode: 0o755},
	})
}

// installEnv is a core of version with an installer for r, living at exe.
func installEnv(t *testing.T, r *release, version string) (Env, *[][]string) {
	t.Helper()
	home := t.TempDir()
	in := r.installer(home)
	exe := writeBin(t, filepath.Join(t.TempDir(), "bin"), "sax")
	var reexecs [][]string
	return Env{
		Version:   version,
		Exe:       exe,
		Getenv:    envOf(map[string]string{"HOME": home}),
		Installer: &in,
		Reexec: func(args []string) error {
			reexecs = append(reexecs, args)
			return nil
		},
	}, &reexecs
}

func TestInstallCommandAtCoreVersion(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.5.0"), "vm": moduleArchive(t, "vm", "v1.5.0")})
	env, reexecs := installEnv(t, r, "v1.5.0")
	code, out, errOut := runPlugin(t, env, "-i", "cm")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "installed cm v1.5.0") || len(*reexecs) != 0 {
		t.Errorf("out %q, reexecs %v", out, *reexecs)
	}
	home := env.Installer.Home
	if got := Installed(home, "v1.5.0"); strings.Join(got, ",") != "cm" {
		t.Errorf("Installed = %v", got)
	}
	// sxp -i with no names updates what's installed; vm stays out
	if code, _, errOut := runPlugin(t, env, "-i"); code != 0 {
		t.Fatalf("update: %s", errOut)
	}
	if got := Installed(home, "v1.5.0"); strings.Join(got, ",") != "cm" {
		t.Errorf("after update Installed = %v", got)
	}
}

func TestInstallCommandNothingInstalled(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.5.0")})
	env, _ := installEnv(t, r, "v1.5.0")
	if code, _, errOut := runPlugin(t, env, "-i"); code != 1 || !strings.Contains(errOut, "no modules installed") {
		t.Errorf("exit %d, %q", code, errOut)
	}
}

func TestInstallCommandUpdatesCoreFirst(t *testing.T) {
	newCore := []byte("new core binary")
	r := newRelease(t, "v1.6.0", map[string][]byte{CoreName: newCore, "cm": moduleArchive(t, "cm", "v1.6.0")})
	env, reexecs := installEnv(t, r, "v1.5.0")
	// term installed for the old version comes along
	writeBin(t, filepath.Join(Dir(env.Installer.Home, "v1.5.0"), "bin"), BinaryName("term"))

	code, out, errOut := runPlugin(t, env, "-i", "cm")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if b, _ := os.ReadFile(env.Exe); !bytes.Equal(b, newCore) {
		t.Errorf("core not replaced: %q", b)
	}
	if !strings.Contains(out, "updated sax v1.5.0 -> v1.6.0") {
		t.Errorf("out = %q", out)
	}
	want := []string{PluginCommand, "-i", "cm", "term"}
	if len(*reexecs) != 1 || strings.Join((*reexecs)[0], " ") != strings.Join(want, " ") {
		t.Errorf("reexecs = %v, want %v", *reexecs, want)
	}
}

func TestInstallCommandManagedCore(t *testing.T) {
	r := newRelease(t, "v1.6.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.6.0")})
	r.addVersion(t, "v1.5.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.5.0")})
	env, reexecs := installEnv(t, r, "v1.5.0")
	env.CoreManaged = "brew upgrade sax"
	before, _ := os.ReadFile(env.Exe)

	code, out, errOut := runPlugin(t, env, "-i", "cm")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "update sax with brew upgrade sax") || !strings.Contains(out, "installed cm v1.5.0") {
		t.Errorf("out = %q", out)
	}
	if after, _ := os.ReadFile(env.Exe); !bytes.Equal(before, after) || len(*reexecs) != 0 {
		t.Error("touched a package-managed core")
	}
}

func TestInstallCommandPrunesOldVersions(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.5.0")})
	env, _ := installEnv(t, r, "v1.5.0")
	old := filepath.Join(Dir(env.Installer.Home, "v1.4.0"), "bin")
	writeBin(t, old, BinaryName("cm"))
	if code, _, errOut := runPlugin(t, env, "-i"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("v1.4.0 left behind: %v", err)
	}
	if got := Installed(env.Installer.Home, "v1.5.0"); strings.Join(got, ",") != "cm" {
		t.Errorf("Installed = %v", got)
	}
}

func TestInstallCommandRefusals(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.5.0")})
	env, _ := installEnv(t, r, "v1.5.0")

	noKeys := env
	noKeys.Installer = nil
	if code, _, errOut := runPlugin(t, noKeys, "-i", "cm"); code != 1 || !strings.Contains(errOut, "no release key") {
		t.Errorf("no keys: exit %d, %q", code, errOut)
	}
	dev := env
	dev.Version = "dev"
	if code, _, errOut := runPlugin(t, dev, "-i", "cm"); code != 1 || !strings.Contains(errOut, "dev build") {
		t.Errorf("dev: exit %d, %q", code, errOut)
	}
	if code, _, errOut := runPlugin(t, env, "-i", "docker"); code != 2 || !strings.Contains(errOut, `no module "docker"`) {
		t.Errorf("unknown: exit %d, %q", code, errOut)
	}
	// a newer-than-latest core (a prerelease) installs at its own version, which has no release
	ahead := env
	ahead.Version = "v1.7.0-rc1"
	if code, _, errOut := runPlugin(t, ahead, "-i", "cm"); code != 1 || !strings.Contains(errOut, "404") {
		t.Errorf("ahead: exit %d, %q", code, errOut)
	}
}

func TestUpdate(t *testing.T) {
	newCore := []byte("new core")
	r := newRelease(t, "v1.6.0", map[string][]byte{CoreName: newCore, "cm": moduleArchive(t, "cm", "v1.6.0")})

	env, reexecs := installEnv(t, r, "v1.6.0")
	var out bytes.Buffer
	if updated, err := Update(context.Background(), env, &out); err != nil || updated {
		t.Errorf("up to date: %v, %v", updated, err)
	}

	env, reexecs = installEnv(t, r, "v1.5.0")
	if updated, err := Update(context.Background(), env, &out); err != nil || !updated {
		t.Fatalf("update: %v, %v", updated, err)
	}
	if b, _ := os.ReadFile(env.Exe); !bytes.Equal(b, newCore) || len(*reexecs) != 0 {
		t.Errorf("core %q, reexecs %v (no modules: no reexec)", b, *reexecs)
	}

	env, reexecs = installEnv(t, r, "v1.5.0")
	writeBin(t, filepath.Join(Dir(env.Installer.Home, "v1.5.0"), "bin"), BinaryName("cm"))
	if _, err := Update(context.Background(), env, &out); err != nil {
		t.Fatal(err)
	}
	if len(*reexecs) != 1 || strings.Join((*reexecs)[0], " ") != "plugin -i cm" {
		t.Errorf("reexecs = %v", *reexecs)
	}

	env, _ = installEnv(t, r, "v1.5.0")
	env.CoreManaged = "brew upgrade sax"
	if _, err := Update(context.Background(), env, &out); err == nil || !strings.Contains(err.Error(), "brew upgrade sax") {
		t.Errorf("managed: %v", err)
	}
}

func TestUpdateCoreRejectsTampered(t *testing.T) {
	r := newRelease(t, "v1.6.0", map[string][]byte{CoreName: []byte("new core")})
	env, _ := installEnv(t, r, "v1.5.0")
	r.files["/download/v1.6.0/sax-"+Platform(runtime.GOOS, runtime.GOARCH)] = []byte("evil core")
	before, _ := os.ReadFile(env.Exe)
	var out bytes.Buffer
	if _, err := Update(context.Background(), env, &out); err == nil {
		t.Fatal("a tampered core was installed")
	}
	if after, _ := os.ReadFile(env.Exe); !bytes.Equal(before, after) {
		t.Error("the core changed")
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(env.Exe), ".download-*"))
	if len(left) != 0 {
		t.Errorf("leftovers: %v", left)
	}
}

func TestOffer(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.5.0")})
	env, _ := installEnv(t, r, "v1.5.0")
	ctx := context.Background()

	var out bytes.Buffer
	if ok, err := Offer(ctx, "cm", env, false, strings.NewReader("y\n"), &out); ok || err != nil || out.Len() != 0 {
		t.Errorf("not interactive: %v, %v, %q", ok, err, out.String())
	}
	if ok, err := Offer(ctx, "cm", env, true, strings.NewReader("n\n"), &out); ok || err != nil {
		t.Errorf("declined: %v, %v", ok, err)
	}
	if !strings.Contains(out.String(), "The cm module isn't installed") {
		t.Errorf("prompt = %q", out.String())
	}
	if len(Installed(env.Installer.Home, "v1.5.0")) != 0 {
		t.Error("installed after no")
	}
	if ok, err := Offer(ctx, "cm", env, true, strings.NewReader("\n"), &out); !ok || err != nil {
		t.Errorf("default yes: %v, %v", ok, err)
	}
	if got := Installed(env.Installer.Home, "v1.5.0"); strings.Join(got, ",") != "cm" {
		t.Errorf("Installed = %v", got)
	}
	if _, err := Offer(ctx, "vm", env, true, strings.NewReader("y\n"), &out); err == nil {
		t.Error("offered a module the release lacks")
	}
	noKeys := env
	noKeys.Installer = nil
	out.Reset()
	if ok, err := Offer(ctx, "cm", noKeys, true, strings.NewReader("y\n"), &out); ok || err != nil || out.Len() != 0 {
		t.Errorf("without keys: %v, %v, %q; want a quiet no", ok, err, out.String())
	}
	// Ctrl-D at the prompt is no
	env2, _ := installEnv(t, r, "v1.5.0")
	if ok, err := Offer(ctx, "cm", env2, true, strings.NewReader(""), &out); ok || err != nil {
		t.Errorf("EOF: %v, %v", ok, err)
	}
	if len(Installed(env2.Installer.Home, "v1.5.0")) != 0 {
		t.Error("installed on EOF")
	}
}

func TestUnion(t *testing.T) {
	if got := union([]string{"cm", "term"}, []string{"term", "vm"}); strings.Join(got, ",") != "cm,term,vm" {
		t.Errorf("union = %v", got)
	}
}

func TestInstallCommandNoUpdateLoop(t *testing.T) {
	r := newRelease(t, "v1.6.0", map[string][]byte{CoreName: []byte("core"), "cm": moduleArchive(t, "cm", "v1.6.0")})
	env, reexecs := installEnv(t, r, "v1.5.0")
	env.UpdatedFrom = "v1.4.0" // this core was just installed by an update
	if code, _, errOut := runPlugin(t, env, "-i", "cm"); code != 1 || !strings.Contains(errOut, "still older than v1.6.0") {
		t.Errorf("exit %d, %q", code, errOut)
	}
	if len(*reexecs) != 0 {
		t.Errorf("reexecs = %v", *reexecs)
	}
}

func TestValidVersion(t *testing.T) {
	for _, v := range []string{"v1.2.3", "v1.14.0-rc1", "v0.1.0-20250101-120000-abc1234", "v1.13.1-dev.40c14c0+scrollback2"} {
		if !ValidVersion(v) {
			t.Errorf("ValidVersion(%q) = false", v)
		}
	}
	for _, v := range []string{"", "dev", "1.2.3", "v1/../x", "../x", "v1..2", `v1\x`, "v1 2", "v"} {
		if ValidVersion(v) {
			t.Errorf("ValidVersion(%q) = true", v)
		}
	}
}

func TestPruneKeepsNonVersions(t *testing.T) {
	home := t.TempDir()
	root := modulesRoot(home)
	for _, d := range []string{"v1.0.0", "v1.1.0", "notes", ".unpack-x"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	Prune(home, "../..") // a bad keep removes nothing
	Prune(home, "v1.1.0")
	entries, _ := os.ReadDir(root)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != ".unpack-x,notes,v1.1.0" {
		t.Errorf("after Prune: %v", names)
	}
}

func TestMergeRefusesSymlinkedDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	src, dst, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	writeBin(t, filepath.Join(src, "bin"), "sax-cm")
	if err := os.Symlink(elsewhere, filepath.Join(dst, "bin")); err != nil {
		t.Fatal(err)
	}
	if err := merge(src, dst); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("merge = %v", err)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "sax-cm")); err == nil {
		t.Error("merge wrote through a symlink")
	}
}

func TestLockModules(t *testing.T) {
	home := t.TempDir()
	unlock, err := lockModules(home)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		u, err := lockModules(home)
		if err == nil {
			u()
		}
		close(done)
	}()
	select {
	case <-done:
		if runtime.GOOS != "windows" {
			t.Error("a second lock didn't wait")
		}
	default:
	}
	unlock()
	<-done
}

// A sax with modules built in, updated to a core-only release, installs
// those modules so nothing the user had goes missing.
func TestUpdateCarriesBuiltinModules(t *testing.T) {
	r := newRelease(t, "v1.6.0", map[string][]byte{CoreName: []byte("new core"), "cm": moduleArchive(t, "cm", "v1.6.0")})
	env, reexecs := installEnv(t, r, "v1.5.0")
	env.Builtin = map[string]bool{"term": true, "cm": true}
	var out bytes.Buffer
	if updated, err := Update(context.Background(), env, &out); err != nil || !updated {
		t.Fatalf("update: %v, %v", updated, err)
	}
	want := PluginCommand + " -i term cm"
	if len(*reexecs) != 1 || strings.Join((*reexecs)[0], " ") != want {
		t.Errorf("reexecs = %v, want [%s]", *reexecs, want)
	}

	env, reexecs = installEnv(t, r, "v1.5.0")
	env.Builtin = map[string]bool{"term": true}
	if code, _, errOut := runPlugin(t, env, "-i", "cm"); code != 0 {
		t.Fatalf("sxp -i cm: %d %s", code, errOut)
	}
	want = PluginCommand + " -i cm term"
	if len(*reexecs) != 1 || strings.Join((*reexecs)[0], " ") != want {
		t.Errorf("sxp -i reexecs = %v, want [%s]", *reexecs, want)
	}
}
