package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestModuleBinaries builds the core and each module as their own
// binaries, as a core-only install with modules lays them out, and runs
// them through the core and its short names.
func TestModuleBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("builds six binaries")
	}
	if runtime.GOOS == "windows" {
		t.Skip("symlinked short names")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	bin := filepath.Join(root, "bin")
	libexec := filepath.Join(root, "libexec", "sax")
	build := func(tags, out string) {
		t.Helper()
		cmd := exec.Command("go", "build", "-tags", tags, "-ldflags", "-X main.version=v7.7.7", "-o", out, ".")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", tags, err, b)
		}
	}
	build("sax_core", filepath.Join(bin, "sax"))
	for _, short := range []string{"sxp", "sxcm", "sxvm", "sxk"} {
		if err := os.Symlink("sax", filepath.Join(bin, short)); err != nil {
			t.Fatal(err)
		}
	}
	run := func(prog string, args ...string) (string, int) {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, prog), args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "SAX_MODULES=")
		b, err := cmd.CombinedOutput()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(b), code
	}

	// core only: modules are missing
	if out, code := run("sxcm", "machine", "ls"); code != 1 || !strings.Contains(out, "the cm module isn't installed: run sxp -i cm") {
		t.Errorf("core only, sxcm: exit %d, %q", code, out)
	}
	if out, code := run("sxk", "get", "pods"); code != 1 || !strings.Contains(out, "the k module isn't installed: run sxp -i k") {
		t.Errorf("core only, sxk: exit %d, %q", code, out)
	}
	if out, code := run("sax", "-l"); code != 1 || !strings.Contains(out, "the term module isn't installed") {
		t.Errorf("core only, sax -l: exit %d, %q", code, out)
	}
	// help and typos need no module
	for _, h := range []string{"help", "--help", "-h"} {
		if out, code := run("sax", h); code != 0 || !strings.Contains(out, "usage: sax <command>") || !strings.Contains(out, "term (not installed: sxp -i term):") {
			t.Errorf("core only, sax %s: exit %d, %q", h, code, out)
		}
	}
	if out, code := run("sax", "pluggin", "--help"); code != 2 || !strings.Contains(out, `unknown command "pluggin": did you mean "plugin"?`) || !strings.Contains(out, "usage: sax <command>") {
		t.Errorf("core only, sax pluggin: exit %d, %q", code, out)
	}
	if out, _ := run("sax", "--module-version"); strings.TrimSpace(out) != "v7.7.7" {
		t.Errorf("--module-version = %q", out)
	}
	if out, code := run("sxcm", "--version"); code != 0 || !strings.Contains(out, "sax v7.7.7") {
		t.Errorf("sxcm --version: exit %d, %q", code, out)
	}
	// a core copied to a module's name must not run itself forever
	build("sax_core", filepath.Join(libexec, "sax-vm"))
	if out, code := run("sxvm", "version"); code != 1 || !strings.Contains(out, "isn't the vm module") {
		t.Errorf("core as sax-vm: exit %d, %q", code, out)
	}

	build("sax_term", filepath.Join(libexec, "sax-term"))
	build("sax_cm", filepath.Join(libexec, "sax-cm"))
	build("sax_vm", filepath.Join(libexec, "sax-vm"))
	// k is its own Go module (kube/), built from there
	k := exec.Command("go", "build", "-ldflags", "-X main.version=v7.7.7", "-o", filepath.Join(libexec, "sax-k"), "./cmd/sax-k")
	k.Dir = "kube"
	if b, err := k.CombinedOutput(); err != nil {
		t.Fatalf("build sax-k: %v\n%s", err, b)
	}

	// help and messages name the command the way it was typed, and the
	// short forms work
	for _, tt := range []struct {
		prog string
		args []string
		want []string
		code int
	}{
		{"sxvm", []string{"version"}, []string{"sxvm v7.7.7"}, 0},
		{"sxk", []string{"version"}, []string{"sxk v7.7.7"}, 0},
		{"sax", []string{"k", "help"}, []string{"usage: sax k version", "sxk is short for sax k."}, 0},
		{"sxk", []string{"help"}, []string{"usage: sxk version"}, 0},
		{"sxk", []string{"bogus"}, []string{`sxk: unknown command "bogus"`}, 2},
		{"sxvm", []string{"v"}, []string{"sxvm v7.7.7"}, 0},
		{"sax", []string{"vm", "v"}, []string{"sax vm v7.7.7"}, 0},
		{"sxcm", []string{"machine", "help"}, []string{"usage: sxcm build", "sxcm m st is\nsxcm machine status", "sxcm is short for sax cm."}, 0},
		{"sxcm", []string{"m", "help"}, []string{"usage: sxcm build"}, 0},
		{"sxcm", []string{"help"}, []string{"usage: sxcm build"}, 0},
		{"sax", []string{"cm", "help"}, []string{"usage: sax cm build", "sxcm is short for sax cm."}, 0},
		{"sxcm", []string{"m", "bogus"}, []string{"sxcm machine: unknown command \"bogus\""}, 2},
		{"sxvm", []string{"bogus"}, []string{"sxvm: unknown command"}, 2},
		{"sxp", []string{"help"}, []string{"usage: sxp [list|ls]", "sxp is short for sax plugin."}, 0},
		{"sax", []string{"plugin", "help"}, []string{"usage: sax plugin [list|ls]"}, 0},
		{"sxp", []string{"i", "nope"}, []string{"sxp: no module \"nope\""}, 2},
		// with term installed: its full help, and a typo still isn't a
		// session name
		{"sax", []string{"help"}, []string{"interactive session picker"}, 0},
		{"sax", []string{"updte"}, []string{`unknown command "updte": did you mean "update"?`}, 2},
	} {
		out, code := run(tt.prog, tt.args...)
		for _, w := range tt.want {
			if code != tt.code || !strings.Contains(out, w) {
				t.Errorf("%s %v: exit %d (want %d), want %q in:\n%s", tt.prog, tt.args, code, tt.code, w, out)
			}
		}
	}
	out, code := run("sxp")
	if code != 0 {
		t.Fatalf("sxp: exit %d, %q", code, out)
	}
	for _, m := range []string{"core", "term", "cm", "vm", "k"} {
		line := ""
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, m+" ") {
				line = l
			}
		}
		if !strings.Contains(line, "v7.7.7") {
			t.Errorf("sxp row %s = %q in:\n%s", m, line, out)
		}
	}
}
