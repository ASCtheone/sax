package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testCompose = `services:
  web:
    image: nginx:alpine
    ports: ["8080:80"]
    depends_on: [api]
  api:
    image: alpine
    command: ["sleep", "infinity"]
volumes:
  data: {}
`

// composeDir writes a compose project and returns the arguments that
// select it.
func composeDir(t *testing.T) map[string]interface{} {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(testCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	return map[string]interface{}{"project_directory": dir, "project_name": "demo"}
}

func with(base map[string]interface{}, kv ...interface{}) map[string]interface{} {
	out := map[string]interface{}{}
	for k, v := range base {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func serviceNames(cs []serviceInfo) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Service+"/"+c.State)
	}
	return strings.Join(out, ",")
}

func TestCMMLifecycle(t *testing.T) {
	s, f := newCMServer(t)
	proj := composeDir(t)

	var up projectResult
	if text, isErr := call(t, s, "sax_cmm_up", proj, &up); isErr {
		t.Fatalf("up: %s", text)
	}
	if up.Project != "demo" || serviceNames(up.Containers) != "api/running,web/running" || !strings.Contains(up.Output, "demo-web-1") {
		t.Fatalf("up = %+v", up)
	}
	if web := up.Containers[1]; web.Name != "demo-web-1" || web.Number != 1 || len(web.Ports) != 1 || web.Ports[0].HostPort != 8080 {
		t.Errorf("web = %+v", web)
	}

	var ps []serviceInfo
	call(t, s, "sax_cmm_ps", with(proj, "services", []interface{}{"web"}), &ps)
	if serviceNames(ps) != "web/running" {
		t.Errorf("ps web = %+v", ps)
	}

	var logs logsResult
	call(t, s, "sax_cmm_logs", with(proj, "lines", 5.0), &logs)
	if logs.Project != "demo" || logs.Lines != 5 || !strings.Contains(logs.Logs, "demo-api-1 | hello") {
		t.Errorf("logs = %+v", logs)
	}

	var ex execResult
	if text, isErr := call(t, s, "sax_cmm_exec", with(proj, "service", "api", "cmd", []interface{}{"id"}), &ex); isErr || ex.Stdout != "id\n" {
		t.Errorf("exec = %+v %s", ex, text)
	}

	var res projectResult
	call(t, s, "sax_cmm_stop", proj, &res)
	if serviceNames(res.Containers) != "api/exited,web/exited" {
		t.Errorf("stop = %+v", res.Containers)
	}
	if text, isErr := call(t, s, "sax_cmm_exec", with(proj, "service", "api", "cmd", []interface{}{"id"}), nil); !isErr || !strings.Contains(text, "not running") {
		t.Errorf("exec in a stopped service = %q", text)
	}
	call(t, s, "sax_cmm_start", proj, &res)
	call(t, s, "sax_cmm_restart", with(proj, "services", []interface{}{"api"}), &res)
	if serviceNames(res.Containers) != "api/running,web/running" {
		t.Errorf("start/restart = %+v", res.Containers)
	}
	call(t, s, "sax_cmm_pull", proj, &res)
	if !strings.Contains(strings.Join(f.log, ";"), "pull nginx:alpine") {
		t.Errorf("pull: %v", f.log)
	}

	var down projectResult
	if text, isErr := call(t, s, "sax_cmm_down", with(proj, "volumes", true), &down); isErr || len(down.Containers) != 0 {
		t.Errorf("down = %+v %s", down, text)
	}
	if len(f.containers) != 0 || len(f.volumes) != 0 {
		t.Errorf("down left %d containers, %d volumes", len(f.containers), len(f.volumes))
	}
}

func TestCMMErrors(t *testing.T) {
	s, f := newCMServer(t)
	proj := composeDir(t)
	cases := []struct {
		tool    string
		args    map[string]interface{}
		errPart string
	}{
		{"sax_cmm_up", with(proj, "build", true, "no_build", true), "incompatible"},
		{"sax_cmm_up", with(proj, "force_recreate", true, "no_recreate", true), "incompatible"},
		{"sax_cmm_up", with(proj, "pull", "sometimes"), "invalid pull"},
		{"sax_cmm_ps", map[string]interface{}{"project_directory": t.TempDir()}, "no configuration file"},
		{"sax_cmm_config", map[string]interface{}{"project_directory": t.TempDir()}, "no configuration file"},
		{"sax_cmm_exec", with(proj, "service", "ghost", "cmd", "ls"), "ghost"},
		{"sax_cmm_exec", with(proj, "service", "api", "cmd", "ls"), "not running"},
	}
	for _, c := range cases {
		if text, isErr := call(t, s, c.tool, c.args, nil); !isErr || !strings.Contains(text, c.errPart) {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, text, c.errPart)
		}
	}
	f.failOn["create"] = errBoom
	if text, isErr := call(t, s, "sax_cmm_up", proj, nil); !isErr || !strings.Contains(text, "boom") {
		t.Errorf("up failure = %q", text)
	}
	f.failOn["stop"] = errBoom
	f.add("demo-api-1", "alpine", "running", map[string]string{composeProjectLabel: "demo", composeServiceLabel: "api",
		composeOneoffLabel: "False", composeNumberLabel: "1"})
	for _, tool := range []string{"sax_cmm_stop", "sax_cmm_down"} {
		if text, isErr := call(t, s, tool, proj, nil); !isErr || !strings.Contains(text, "boom") {
			t.Errorf("%s failure = %q", tool, text)
		}
	}
	f.failOn["list"] = errBoom
	for _, tool := range []string{"sax_cmm_ps", "sax_cmm_logs"} {
		if _, isErr := call(t, s, tool, proj, nil); !isErr {
			t.Errorf("%s: list failure not reported", tool)
		}
	}
}

func TestCMMConfig(t *testing.T) {
	s, _ := newCMServer(t)
	proj := composeDir(t)
	var cfg configResult
	call(t, s, "sax_cmm_config", proj, &cfg)
	if cfg.Project != "demo" || strings.Join(cfg.Services, ",") != "api,web" || !strings.Contains(cfg.YAML, "nginx:alpine") || cfg.Truncated {
		t.Errorf("config = %+v", cfg)
	}
	var only configResult
	call(t, s, "sax_cmm_config", with(proj, "services_only", true), &only)
	if only.YAML != "" || len(only.Services) != 2 {
		t.Errorf("services_only = %+v", only)
	}
}
