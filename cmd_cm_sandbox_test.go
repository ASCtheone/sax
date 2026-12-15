//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeHome is a home with a project, ~/.sax, and a directory outside it,
// all with symlinks resolved.
func fakeHome(t *testing.T) (home, project, outside string, env workspaceEnv) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(root, "home")
	project = filepath.Join(home, "My App")
	outside = filepath.Join(root, "srv")
	for _, d := range []string{project, filepath.Join(home, ".sax", "machines"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env = workspaceEnv{home: home, shared: home, protected: []string{filepath.Join(home, ".sax")}}
	return home, project, outside, env
}

func TestParseSandboxRun(t *testing.T) {
	t.Setenv("SAX_SBX_TEST", "from-host")
	home, project, outside, env := fakeHome(t)
	r, err := parseSandboxRun([]string{"--machine", "dev", "--allow", "github.com", "--allow", "*.npmjs.org,pypi.org",
		"-e", "A=1", "-e", "SAX_SBX_TEST", "-u", "1000", "--rm", "node:22", "npm", "test"}, project, env)
	if err != nil {
		t.Fatal(err)
	}
	o := r.opts
	if r.machine != "dev" || o.Image != "node:22" || !slices.Equal(o.Cmd, []string{"npm", "test"}) || o.User != "1000" || !o.Rm {
		t.Fatalf("parsed %+v", r)
	}
	if o.Name != "sandbox-my-app" || o.Workspace != project {
		t.Fatalf("name %q workspace %q", o.Name, o.Workspace)
	}
	if !slices.Equal(o.Allow, []string{"github.com", "*.npmjs.org,pypi.org"}) || !slices.Equal(o.Env, []string{"A=1", "SAX_SBX_TEST=from-host"}) {
		t.Fatalf("allow %v env %v", o.Allow, o.Env)
	}

	t.Setenv("SAX_SBX_TOKEN", "tok")
	r, err = parseSandboxRun([]string{"--cred", "api.test=env:SAX_SBX_TOKEN", "--cred", "b.test=env:SAX_SBX_TOKEN,header=x-api-key", "alpine"}, project, env)
	if err != nil || len(r.opts.Creds) != 2 || r.opts.Creds[0].Value != "Bearer tok" || r.opts.Creds[1].Header != "x-api-key" {
		t.Fatalf("creds: %+v %v", r.opts.Creds, err)
	}
	if _, err := parseSandboxRun([]string{"--cred", "api.test=env:SAX_SBX_UNSET_VAR", "alpine"}, project, env); err == nil {
		t.Fatal("an unset variable accepted")
	}

	link := filepath.Join(home, "link")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	r, err = parseSandboxRun([]string{"--workspace", link, "--name", "ag", "-d", "alpine"}, home, env)
	if err != nil || r.opts.Workspace != project || r.opts.Name != "ag" || !r.opts.Detach || r.machine != "default" {
		t.Fatalf("symlinked workspace: %+v %v", r, err)
	}
	r, err = parseSandboxRun([]string{"--no-workspace", "alpine"}, filepath.Join(outside, "zz"), env)
	if err != nil || r.opts.Workspace != "" || r.opts.Name != "sandbox-zz" {
		t.Fatalf("no workspace: %+v %v", r, err)
	}
	linux := workspaceEnv{home: home, protected: env.protected}
	r, err = parseSandboxRun([]string{"alpine"}, outside, linux) // Linux: everything is shared
	if err != nil || r.opts.Workspace != outside {
		t.Fatalf("linux: %+v %v", r, err)
	}
	r, err = parseSandboxRun([]string{"--unsafe-workspace", "alpine"}, home, env)
	if err != nil || r.opts.Workspace != home {
		t.Fatalf("--unsafe-workspace: %+v %v", r, err)
	}
	bad := []struct {
		args []string
		want string
	}{
		{nil, "needs an image"},
		{[]string{"--bogus", "alpine"}, "not defined"},
		{[]string{"--name", "-x", "alpine"}, "invalid sandbox name"},
		{[]string{"--workspace", outside, "alpine"}, "only directory the machine shares"},
		{[]string{"--workspace", home, "alpine"}, "home directory"},
		{[]string{"--workspace", "/", "alpine"}, "root directory"},
		{[]string{"--workspace", filepath.Join(home, ".sax", "machines"), "alpine"}, "engine sockets"},
		{[]string{"--workspace", filepath.Join(home, "nope"), "alpine"}, "no such file"},
		{[]string{"-d", "--rm", "alpine"}, "don't go together"},
	}
	for _, b := range bad {
		if _, err := parseSandboxRun(b.args, project, env); err == nil || !strings.Contains(err.Error(), b.want) {
			t.Errorf("parseSandboxRun(%v) = %v, want %q", b.args, err, b.want)
		}
	}
	if _, err := parseSandboxRun([]string{"alpine"}, filepath.Dir(home), linux); err == nil || !strings.Contains(err.Error(), "engine sockets") {
		t.Fatalf("a parent of ~/.sax: %v", err)
	}
}

func TestCurrentWorkspaceEnv(t *testing.T) {
	env := currentWorkspaceEnv()
	if env.home == "" || !slices.Contains(env.protected, filepath.Join(env.home, ".sax")) {
		t.Fatalf("env %+v", env)
	}
	if realPath("relative") == "relative" {
		t.Fatal("realPath makes paths absolute")
	}
}

func TestDoCMSandboxDispatch(t *testing.T) {
	restore := cmmSocket
	t.Cleanup(func() { cmmSocket = restore })
	cmmSocket = func(string) (string, error) { return filepath.Join(t.TempDir(), "none.sock"), nil }
	tests := []struct {
		args []string
		code int
		out  string
	}{
		{nil, 2, "usage: sax cm sandbox"},
		{[]string{"help"}, 0, "usage: sax cm sandbox"},
		{[]string{"nope"}, 1, `unknown command "nope"`},
		{[]string{"run"}, 2, "run needs an image"},
		{[]string{"rm"}, 2, "rm needs a sandbox name"},
		{[]string{"ls", "extra"}, 2, "unexpected argument"},
		{[]string{"ls", "--bogus"}, 2, "flag provided but not defined"},
		{[]string{"ls", "--machine", "m1"}, 1, "not running"},
		{[]string{"rm", "--machine", "m1", "sb"}, 1, "not running"},
		{[]string{"run", "--no-workspace", "--machine", "m1", "alpine"}, 1, "not running"},
	}
	for _, tt := range tests {
		var out bytes.Buffer
		if code := doCMSandbox(tt.args, &out, &out); code != tt.code || !strings.Contains(out.String(), tt.out) {
			t.Errorf("doCMSandbox(%v) = %d %q, want %d containing %q", tt.args, code, out.String(), tt.code, tt.out)
		}
	}
}
