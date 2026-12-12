package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseSandboxRun(t *testing.T) {
	t.Setenv("SAX_SBX_TEST", "from-host")
	r, err := parseSandboxRun([]string{"--machine", "dev", "--allow", "github.com", "--allow", "*.npmjs.org,pypi.org",
		"-e", "A=1", "-e", "SAX_SBX_TEST", "-u", "1000", "--rm", "node:22", "npm", "test"}, "/home/me/My App", "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	o := r.opts
	if r.machine != "dev" || o.Image != "node:22" || !slices.Equal(o.Cmd, []string{"npm", "test"}) || o.User != "1000" || !o.Rm {
		t.Fatalf("parsed %+v", r)
	}
	if o.Name != "sandbox-my-app" || o.Workspace != "/home/me/My App" {
		t.Fatalf("name %q workspace %q", o.Name, o.Workspace)
	}
	if !slices.Equal(o.Allow, []string{"github.com", "*.npmjs.org,pypi.org"}) || !slices.Equal(o.Env, []string{"A=1", "SAX_SBX_TEST=from-host"}) {
		t.Fatalf("allow %v env %v", o.Allow, o.Env)
	}

	r, err = parseSandboxRun([]string{"--workspace", "/home/me/w/x", "--name", "ag", "-d", "alpine"}, "/home/me", "/home/me")
	if err != nil || r.opts.Workspace != "/home/me/w/x" || r.opts.Name != "ag" || !r.opts.Detach || r.machine != "default" {
		t.Fatalf("parsed %+v %v", r, err)
	}
	r, err = parseSandboxRun([]string{"--no-workspace", "alpine"}, "/tmp/zz", "/home/me")
	if err != nil || r.opts.Workspace != "" || r.opts.Name != "sandbox-zz" {
		t.Fatalf("no workspace: %+v %v", r, err)
	}
	r, err = parseSandboxRun([]string{"alpine"}, "/srv/app", "") // Linux: everything is shared
	if err != nil || r.opts.Workspace != "/srv/app" {
		t.Fatalf("linux: %+v %v", r, err)
	}
	bad := [][]string{
		nil,
		{"--bogus", "alpine"},
		{"--name", "-x", "alpine"},
		{"--workspace", "/etc", "alpine"},
		{"--workspace", "/home/meme", "alpine"},
	}
	for _, args := range bad {
		if _, err := parseSandboxRun(args, "/home/me/p", "/home/me"); err == nil {
			t.Errorf("parseSandboxRun(%v) accepted", args)
		}
	}
}

func TestSandboxWorkspaceRelative(t *testing.T) {
	got, err := sandboxWorkspace(".", "")
	if err != nil || !filepath.IsAbs(got) {
		t.Fatalf("workspace %q %v", got, err)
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
