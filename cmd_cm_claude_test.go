//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/claudelogin"
	"github.com/asc/sax/internal/sandbox"
)

// fakeClaude points claudeHost at a host whose only login is token (none
// when empty), and records saves.
func fakeClaude(t *testing.T, token string) *[]string {
	t.Helper()
	saved := &[]string{}
	old := claudeHost
	t.Cleanup(func() { claudeHost = old })
	claudeHost = func() claudelogin.Host {
		return claudelogin.Host{
			Getenv:   func(k string) string { return map[string]string{claudelogin.EnvToken: token}[k] },
			Keychain: func(string) ([]byte, error) { return nil, errors.New("none") },
			ReadFile: func(string) ([]byte, error) { return nil, os.ErrNotExist },
			Store:    func(tok string) error { *saved = append(*saved, tok); return nil },
			Home:     "/nowhere",
			Now:      time.Now,
		}
	}
	return saved
}

func TestParseSandboxRunClaude(t *testing.T) {
	_, project, _, env := fakeHome(t)
	r, err := parseSandboxRun([]string{"--claude", "img", "claude"}, project, env)
	if err != nil || !r.claude {
		t.Fatalf("--claude: %+v %v", r, err)
	}
	fakeClaude(t, "sk-ant-oat01-host")
	var errOut bytes.Buffer
	o, err := withClaude(r.opts, claudeHost(), &errOut)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Creds) != 1 || o.Creds[0].Value != "Bearer sk-ant-oat01-host" || !slices.Contains(o.Allow, "@claude") ||
		!slices.Contains(o.Env, claudelogin.EnvToken+"="+claudelogin.Placeholder) || len(o.HomeFiles) != 1 {
		t.Fatalf("options %+v", o)
	}
	if !strings.Contains(errOut.String(), claudelogin.SourceEnv) || strings.Contains(errOut.String(), "sk-ant") {
		t.Fatalf("stderr %q", errOut.String())
	}
	fakeClaude(t, "")
	if _, err := withClaude(r.opts, claudeHost(), &errOut); err == nil || !strings.Contains(err.Error(), "no Claude login") {
		t.Fatalf("no login: %v", err)
	}
}

func TestDoCMClaude(t *testing.T) {
	cmmSocket = func(string) (string, error) { return filepath.Join(t.TempDir(), "none.sock"), nil }
	t.Cleanup(func() { cmmSocket = cmmSocketReal })
	saved := fakeClaude(t, "sk-ant-oat01-host")
	forgot := 0
	oldForget := forgetClaude
	forgetClaude = func() error { forgot++; return nil }
	t.Cleanup(func() { forgetClaude = oldForget })
	tests := []struct {
		args []string
		in   string
		code int
		out  string
	}{
		{nil, "", 2, "usage: sax cm claude"},
		{[]string{"help"}, "", 0, "setup-token"},
		{[]string{"nope"}, "", 2, `unknown command "nope"`},
		{[]string{"status"}, "", 0, "Claude login: $CLAUDE_CODE_OAUTH_TOKEN"},
		{[]string{"status", "x"}, "", 2, "takes no arguments"},
		{[]string{"login"}, "sk-ant-oat01-new\n", 0, "saved"},
		{[]string{"login"}, "two words\n", 1, "isn't a token"},
		{[]string{"login", "x"}, "", 2, "takes no arguments"},
		{[]string{"logout"}, "", 0, "deleted"},
		{[]string{"logout", "x"}, "", 2, "takes no arguments"},
		{[]string{"network"}, "", 2, "network needs a name"},
		{[]string{"network", "bad name"}, "", 2, "invalid sandbox name"},
		{[]string{"network", "--allow-preset", "nope", "n"}, "", 2, "nope"},
		{[]string{"net", "--machine", "m1", "n"}, "", 1, "not running"},
	}
	for _, tt := range tests {
		var out bytes.Buffer
		if code := doCMClaude(tt.args, strings.NewReader(tt.in), &out, &out); code != tt.code || !strings.Contains(out.String(), tt.out) {
			t.Errorf("doCMClaude(%v) = %d %q, want %d containing %q", tt.args, code, out.String(), tt.code, tt.out)
		}
	}
	if !slices.Equal(*saved, []string{"sk-ant-oat01-new"}) || forgot != 1 {
		t.Fatalf("saved %v, forgot %d", *saved, forgot)
	}
	fakeClaude(t, "")
	var out bytes.Buffer
	if code := doCMClaude([]string{"network", "n"}, nil, &out, &out); code != 1 || !strings.Contains(out.String(), "no Claude login") {
		t.Fatalf("network without a login = %d %q", code, out.String())
	}
}

func TestParseClaudeNetwork(t *testing.T) {
	n, err := parseClaudeNetwork([]string{"cc"})
	if err != nil || n.name != "cc" || n.machine != "default" || !slices.Equal(n.allow, []string{"*"}) {
		t.Fatalf("defaults: %+v %v", n, err)
	}
	n, err = parseClaudeNetwork([]string{"--machine", "m", "--allow", "github.com", "--allow-preset", "npm", "cc"})
	if err != nil || n.machine != "m" || !slices.Equal(n.allow, []string{"github.com", "@npm"}) {
		t.Fatalf("flags: %+v %v", n, err)
	}
	if _, err := parseClaudeNetwork([]string{"a", "b"}); err == nil {
		t.Fatal("two names accepted")
	}
}

func TestClaudeDockerArgs(t *testing.T) {
	args := claudeDockerArgs(sandbox.Network{Name: "sax-sandbox-cc", Proxy: "10.0.0.1:3128"}, []string{"K=V"})
	if args[0] != "--network" || args[1] != "sax-sandbox-cc" || args[len(args)-2] != "-e" || args[len(args)-1] != "K=V" {
		t.Fatalf("args %v", args)
	}
}
