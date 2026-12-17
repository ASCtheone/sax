package mcp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/claudelogin"
	"github.com/asc/sax/internal/sandbox"
)

// sandboxHome fakes a home with a project inside; the server's working
// directory is the project.
// fakeClaudeHost has token as its only login (none when empty).
func fakeClaudeHost(token string) claudelogin.Host {
	return claudelogin.Host{
		Getenv:   func(k string) string { return map[string]string{claudelogin.EnvToken: token}[k] },
		Keychain: func(string) ([]byte, error) { return nil, errors.New("none") },
		ReadFile: func(string) ([]byte, error) { return nil, os.ErrNotExist },
		Home:     "/nowhere",
		Now:      time.Now,
	}
}

func sandboxHome(t *testing.T) (home, project string) {
	t.Helper()
	home = sandbox.RealPath(t.TempDir())
	project = filepath.Join(home, "code", "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	oldEnv, oldWD, oldLookup := sandboxWorkspaceEnv, workingDir, lookupEnv
	sandboxWorkspaceEnv = func() sandbox.WorkspaceEnv {
		return sandbox.WorkspaceEnv{Home: home, Shared: home, Protected: []string{filepath.Join(home, ".sax")}}
	}
	workingDir = func() (string, error) { return project, nil }
	lookupEnv = func(k string) (string, bool) {
		if k == "TOKEN" {
			return "t0k", true
		}
		return "", false
	}
	oldClaude := claudeHost
	claudeHost = func() claudelogin.Host { return fakeClaudeHost("sk-ant-oat01-mcp") }
	t.Cleanup(func() { sandboxWorkspaceEnv, workingDir, lookupEnv, claudeHost = oldEnv, oldWD, oldLookup, oldClaude })
	return home, project
}

func TestSandboxOptions(t *testing.T) {
	home, project := sandboxHome(t)
	cases := []struct {
		name    string
		args    toolArgs
		want    func(sandbox.Options) bool
		errPart string
	}{
		{name: "defaults", args: toolArgs{"image": "alpine"}, want: func(o sandbox.Options) bool {
			return o.Workspace == project && o.Name == "sandbox-proj" && o.Detach && len(o.Allow) == 0
		}},
		{name: "env", args: toolArgs{"image": "alpine", "env": []interface{}{"A=1", "TOKEN", "UNSET"}}, want: func(o sandbox.Options) bool {
			return strings.Join(o.Env, ",") == "A=1,TOKEN=t0k"
		}},
		{name: "no workspace", args: toolArgs{"image": "alpine", "no_workspace": true, "name": "box"}, want: func(o sandbox.Options) bool {
			return o.Workspace == "" && o.Name == "box"
		}},
		{name: "attached rm", args: toolArgs{"image": "alpine", "detach": false, "rm": true}, want: func(o sandbox.Options) bool {
			return !o.Detach && o.Rm
		}},
		{name: "home refused", args: toolArgs{"image": "alpine", "workspace": home}, errPart: "home directory"},
		{name: "home unsafe", args: toolArgs{"image": "alpine", "workspace": home, "unsafe_workspace": true}, want: func(o sandbox.Options) bool {
			return o.Workspace == home
		}},
		{name: "outside share", args: toolArgs{"image": "alpine", "workspace": t.TempDir()}, errPart: "outside"},
		{name: "rm detached", args: toolArgs{"image": "alpine", "rm": true}, errPart: "detach false"},
		{name: "bad name", args: toolArgs{"image": "alpine", "name": "-x"}, errPart: "name"},
		{name: "creds", args: toolArgs{"image": "alpine", "creds": []interface{}{"api.test=env:TOKEN"}}, want: func(o sandbox.Options) bool {
			return len(o.Creds) == 1 && o.Creds[0].Host == "api.test" && o.Creds[0].Value == "Bearer t0k"
		}},
		{name: "creds unset", args: toolArgs{"image": "alpine", "creds": []interface{}{"api.test=env:UNSET_SAX_VAR"}}, errPart: "not set"},
		{name: "claude", args: toolArgs{"image": "alpine", "claude": true}, want: func(o sandbox.Options) bool {
			return len(o.Creds) == 1 && o.Creds[0].Value == "Bearer sk-ant-oat01-mcp" && strings.Contains(strings.Join(o.Env, ","), claudelogin.Placeholder) &&
				strings.Join(o.Allow, ",") == "@claude" && len(o.HomeFiles) == 1
		}},
		{name: "claude and an api cred", args: toolArgs{"image": "alpine", "claude": true, "creds": []interface{}{"api.anthropic.com=env:TOKEN"}}, errPart: "drop the --cred"},
		{name: "creds no files", args: toolArgs{"image": "alpine", "creds": []interface{}{"x.test=file:/etc/hostname"}}, errPart: "env:"},
	}
	for _, c := range cases {
		o, err := sandboxOptions(c.args)
		if c.errPart != "" {
			if err == nil || !strings.Contains(err.Error(), c.errPart) {
				t.Errorf("%s: err = %v, want %q", c.name, err, c.errPart)
			}
			continue
		}
		if err != nil || !c.want(o) {
			t.Errorf("%s: %+v %v", c.name, o, err)
		}
	}
	claudeHost = func() claudelogin.Host { return fakeClaudeHost("") }
	if _, err := sandboxOptions(toolArgs{"image": "alpine", "claude": true}); err == nil || !strings.Contains(err.Error(), "no Claude login") {
		t.Errorf("no login: %v", err)
	}
	workingDir = func() (string, error) { return "", errors.New("no cwd") }
	if _, err := sandboxOptions(toolArgs{"image": "alpine"}); err == nil {
		t.Error("cwd failure not reported")
	}
}

func TestCMSandboxLifecycle(t *testing.T) {
	_, project := sandboxHome(t)
	s, f := newCMServer(t)
	f.images["alpine"] = "sha256:a"

	var run sandboxRunResult
	if text, isErr := call(t, s, "sax_cm_sandbox_run", map[string]interface{}{"image": "alpine", "allow": []interface{}{"example.com"}}, &run); isErr {
		t.Fatalf("run: %s", text)
	}
	if run.Name != "sandbox-proj" || run.State != "running" || run.Workspace != project || run.Allow[0] != "example.com" {
		t.Errorf("run = %+v", run)
	}
	var list []sandboxInfo
	call(t, s, "sax_cm_sandbox_list", map[string]interface{}{}, &list)
	if len(list) != 1 || list[0].Name != "sandbox-proj" || list[0].Workspace != project {
		t.Errorf("list = %+v", list)
	}
	if text, isErr := call(t, s, "sax_cm_sandbox_run", map[string]interface{}{"image": "alpine"}, nil); !isErr || !strings.Contains(text, "already exists") {
		t.Errorf("second run = %q", text)
	}
	var rm removed
	if text, isErr := call(t, s, "sax_cm_sandbox_rm", map[string]interface{}{"name": "sandbox-proj"}, &rm); isErr || rm.Removed[0] != "sandbox-proj" {
		t.Errorf("rm = %s", text)
	}
	if len(f.containers) != 0 || len(f.networks) != 0 {
		t.Errorf("rm left %d containers, %d networks", len(f.containers), len(f.networks))
	}
	f.add("other", "alpine", "running", nil)
	if text, isErr := call(t, s, "sax_cm_sandbox_rm", map[string]interface{}{"name": []interface{}{"other"}}, nil); !isErr || !strings.Contains(text, "not a sax sandbox") {
		t.Errorf("rm of a foreign container = %q", text)
	}
}

func TestCMSandboxAttached(t *testing.T) {
	sandboxHome(t)
	s, f := newCMServer(t)
	f.images["alpine"] = "sha256:a"
	var run sandboxRunResult
	text, isErr := call(t, s, "sax_cm_sandbox_run", map[string]interface{}{"image": "alpine", "name": "job", "detach": false, "rm": true,
		"no_workspace": true, "cmd": []interface{}{"echo", "hi"}}, &run)
	if isErr {
		t.Fatalf("run: %s", text)
	}
	if run.ExitCode == nil || *run.ExitCode != 0 || run.Stdout != "hello\n" || run.Stderr != "err\n" || !run.Removed || run.State != "exited" {
		t.Errorf("run = %+v", run)
	}
	if len(f.containers) != 0 {
		t.Error("rm left the sandbox")
	}
	if text, isErr := call(t, s, "sax_cm_sandbox_run", map[string]interface{}{"image": "alpine", "rm": true}, nil); !isErr || !strings.Contains(text, "detach false") {
		t.Errorf("rm detached = %q", text)
	}
	f.failOn["create"] = errBoom
	if text, isErr := call(t, s, "sax_cm_sandbox_run", map[string]interface{}{"image": "alpine", "name": "j2", "detach": false}, nil); !isErr || !strings.Contains(text, "boom") {
		t.Errorf("create failure = %q", text)
	}
	if text, isErr := call(t, s, "sax_cm_sandbox_run", map[string]interface{}{"image": "alpine", "name": "j3"}, nil); !isErr || !strings.Contains(text, "boom") {
		t.Errorf("detached create failure = %q", text)
	}
	f.failOn["list"] = errBoom
	if _, isErr := call(t, s, "sax_cm_sandbox_list", map[string]interface{}{}, nil); !isErr {
		t.Error("list failure not reported")
	}
}
