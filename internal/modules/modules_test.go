package modules

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestAlias(t *testing.T) {
	tests := []struct {
		prog string
		args []string
		want []string
	}{
		{"/usr/local/bin/sxcm", []string{"machine", "start"}, []string{"cm", "machine", "start"}},
		{"sxvm", nil, []string{"vm"}},
		{"sxp", []string{"-i", "cm"}, []string{"plugin", "-i", "cm"}},
		{`C:\sax\sxp.exe`, nil, []string{"plugin"}},
		{"/usr/local/bin/sax", []string{"cm"}, []string{"cm"}},
		{"sax-term", []string{"-l"}, []string{"-l"}},
	}
	for _, tt := range tests {
		prog := tt.prog
		if runtime.GOOS != "windows" {
			prog = strings.ReplaceAll(prog, `\`, "/")
		}
		if got := Alias(prog, tt.args); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Alias(%q, %q) = %q, want %q", tt.prog, tt.args, got, tt.want)
		}
	}
}

func TestFor(t *testing.T) {
	tests := map[string]string{
		"":                    "term",
		"cm machine start":    "cm",
		"vm status":           "vm",
		"cmm up":              "term",
		"mcp":                 "term",
		"-a work":             "term",
		"nx serve app":        "term",
		"cmd-that-is-not-cm":  "term",
		"vmstat":              "term",
		"cm":                  "cm",
		"plugin -i cm":        "term", // the core handles plugin before routing
		"--version (handled)": "term",
	}
	for line, want := range tests {
		if got := For(strings.Fields(line)); got != want {
			t.Errorf("For(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestKnown(t *testing.T) {
	for _, n := range []string{"term", "cm", "vm"} {
		if !Known(n) {
			t.Errorf("Known(%q) = false", n)
		}
	}
	if Known("core") || Known("") || Known("docker") {
		t.Error("Known accepts a non-module")
	}
}

// writeBin makes an executable file dir/name.
func writeBin(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestFindOrder(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	prefix := filepath.Join(root, "prefix")
	exe := writeBin(t, filepath.Join(prefix, "bin"), "sax")
	bin := BinaryName("cm")

	// nothing installed
	if p, ok := Find("cm", "v1.0.0", exe, envOf(map[string]string{"HOME": home})); ok {
		t.Fatalf("found %s with nothing installed", p)
	}

	next := writeBin(t, filepath.Join(prefix, "bin"), bin)
	assertFind(t, "next to exe", exe, home, "", next)

	packaged := writeBin(t, filepath.Join(prefix, "libexec", "sax"), bin)
	assertFind(t, "package libexec", exe, home, "", packaged)

	user := writeBin(t, Dir(home, "v1.0.0"), bin)
	assertFind(t, "user modules dir", exe, home, "", user)

	// another version's user dir is ignored
	writeBin(t, Dir(home, "v0.9.0"), BinaryName("vm"))
	if p, ok := Find("vm", "v1.0.0", exe, envOf(map[string]string{"HOME": home})); ok {
		t.Errorf("found another version's module %s", p)
	}

	override := writeBin(t, filepath.Join(root, "dev"), bin)
	assertFind(t, "SAX_MODULES", exe, home, filepath.Join(root, "dev"), override)
}

func assertFind(t *testing.T, what, exe, home, modulesDir, want string) {
	t.Helper()
	got, ok := Find("cm", "v1.0.0", exe, envOf(map[string]string{"HOME": home, "SAX_MODULES": modulesDir}))
	if !ok || !sameFile(t, got, want) {
		t.Errorf("%s: Find = %q, %v; want %q", what, got, ok, want)
	}
}

func TestFindFollowsSymlinkedExe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := t.TempDir()
	prefix := filepath.Join(root, "usr", "local", "sax")
	real := writeBin(t, filepath.Join(prefix, "bin"), "sax")
	want := writeBin(t, filepath.Join(prefix, "libexec", "sax"), BinaryName("term"))
	link := filepath.Join(root, "bin", "sax")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, ok := Find("term", "v1.0.0", link, envOf(map[string]string{"HOME": filepath.Join(root, "home")}))
	if !ok || !sameFile(t, got, want) {
		t.Errorf("Find via symlink = %q, %v; want %q", got, ok, want)
	}
}

func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

func TestFindSkipsNonExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no exec bit on Windows")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, BinaryName("cm")), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if p, ok := Find("cm", "v1", "", envOf(map[string]string{"SAX_MODULES": dir, "HOME": dir})); ok {
		t.Errorf("found non-executable %s", p)
	}
	if err := os.Mkdir(filepath.Join(dir, BinaryName("vm")), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, ok := Find("vm", "v1", "", envOf(map[string]string{"SAX_MODULES": dir, "HOME": dir})); ok {
		t.Errorf("found a directory %s", p)
	}
}

func TestBinaryName(t *testing.T) {
	want := "sax-cm"
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	if got := BinaryName("cm"); got != want {
		t.Errorf("BinaryName = %q, want %q", got, want)
	}
}

func pluginEnv(t *testing.T, builtin map[string]bool, latest string, latestErr error) Env {
	t.Helper()
	dir := t.TempDir()
	return Env{
		Version: "v1.2.0",
		Builtin: builtin,
		Getenv:  envOf(map[string]string{"HOME": dir, "SAX_MODULES": dir}),
		Latest: func(context.Context) (string, error) {
			return latest, latestErr
		},
		Probe: func(_ context.Context, path string) (string, error) {
			b, err := os.ReadFile(path + ".version")
			return strings.TrimSpace(string(b)), err
		},
	}
}

func runPlugin(t *testing.T, env Env, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Plugin(context.Background(), args, env, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestPluginList(t *testing.T) {
	env := pluginEnv(t, map[string]bool{"term": true}, "v1.3.0", nil)
	dir := env.Getenv("SAX_MODULES")
	writeBin(t, dir, BinaryName("cm"))
	if err := os.WriteFile(filepath.Join(dir, BinaryName("cm")+".version"), []byte("v1.1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := runPlugin(t, env)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{
		"MODULE", "LATEST",
		"core", "v1.3.0", "update available",
		"v1.2.0 (built in)",
		"doesn't match sax v1.2.0: sxp -i cm",
		"not installed: sxp -i vm",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	if code, again, _ := runPlugin(t, env, "ls"); code != 0 || again != out {
		t.Errorf("ls differs from the bare listing:\n%s", again)
	}
}

func TestPluginListUpToDate(t *testing.T) {
	env := pluginEnv(t, map[string]bool{"term": true, "cm": true, "vm": true}, "v1.2.0", nil)
	_, out, _ := runPlugin(t, env, "list")
	if strings.Count(out, "up to date") != 4 {
		t.Errorf("want 4 up to date rows:\n%s", out)
	}
}

func TestPluginListOffline(t *testing.T) {
	env := pluginEnv(t, nil, "", errors.New("no network"))
	code, out, _ := runPlugin(t, env)
	if code != 0 || !strings.Contains(out, "latest release unknown") {
		t.Errorf("exit %d, output:\n%s", code, out)
	}
	if strings.Contains(out, "up to date") || strings.Contains(out, "update available") {
		t.Errorf("claims a status without the latest release:\n%s", out)
	}
}

func TestPluginListProbeError(t *testing.T) {
	env := pluginEnv(t, nil, "v1.2.0", nil)
	writeBin(t, env.Getenv("SAX_MODULES"), BinaryName("vm")) // no .version: probe fails
	_, out, _ := runPlugin(t, env)
	if !strings.Contains(out, "vm") || !strings.Contains(out, "?") {
		t.Errorf("a failing probe isn't shown:\n%s", out)
	}
}

func TestPluginInstall(t *testing.T) {
	env := pluginEnv(t, nil, "", nil)
	tests := []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"-i"}, 2, "name a module"},
		{[]string{"--install", "docker"}, 2, `no module "docker"`},
		{[]string{"-i", "cm", "nope"}, 2, `no module "nope"`},
		{[]string{"install", "cm"}, 1, "isn't available yet"},
		{[]string{"-i", "term", "vm"}, 1, "isn't available yet"},
	}
	for _, tt := range tests {
		code, _, errOut := runPlugin(t, env, tt.args...)
		if code != tt.code || !strings.Contains(errOut, tt.msg) {
			t.Errorf("%q: exit %d, %q; want %d, %q", tt.args, code, errOut, tt.code, tt.msg)
		}
	}
}

func TestPluginHelpAndUnknown(t *testing.T) {
	env := pluginEnv(t, nil, "", nil)
	for _, h := range []string{"-h", "--help", "help"} {
		if code, out, _ := runPlugin(t, env, h); code != 0 || !strings.Contains(out, "sxp -i") {
			t.Errorf("%s: exit %d, %q", h, code, out)
		}
	}
	if code, _, errOut := runPlugin(t, env, "frob"); code != 2 || !strings.Contains(errOut, `unknown command "frob"`) {
		t.Errorf("unknown: exit %d, %q", code, errOut)
	}
}

func TestProbeBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	dir := t.TempDir()
	ok := filepath.Join(dir, "ok")
	if err := os.WriteFile(ok, []byte("#!/bin/sh\n[ \"$1\" = --module-version ] && echo v1.4.0 && echo extra\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if v, err := ProbeBinary(context.Background(), ok); err != nil || v != "v1.4.0" {
		t.Errorf("ProbeBinary = %q, %v", v, err)
	}
	fail := filepath.Join(dir, "fail")
	if err := os.WriteFile(fail, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ProbeBinary(context.Background(), fail); err == nil || !strings.Contains(err.Error(), "exit 3") {
		t.Errorf("failing probe: %v", err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ProbeBinary(context.Background(), empty); err == nil {
		t.Error("an empty answer is a version")
	}
	if _, err := ProbeBinary(context.Background(), filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing binary is a version")
	}
}

func TestIsSelf(t *testing.T) {
	dir := t.TempDir()
	core := writeBin(t, dir, "sax")
	mod := writeBin(t, dir, BinaryName("term"))
	if IsSelf(mod, core, "term") {
		t.Error("a separate module binary is self")
	}
	if !IsSelf(core, core, "term") {
		t.Error("the core itself isn't self")
	}
	if !IsSelf(mod, mod, "term") {
		t.Error("a binary named sax-term without term isn't self")
	}
	if IsSelf(mod, "", "term") {
		t.Error("unknown exe is self")
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(core, link); err != nil {
			t.Fatal(err)
		}
		if !IsSelf(link, core, "cm") {
			t.Error("a symlink to the core isn't self")
		}
	}
}
