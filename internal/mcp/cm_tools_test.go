package mcp

import (
	"errors"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
)

func TestRegisterCMTools(t *testing.T) {
	s := NewServer("sax", "test")
	RegisterAllTools(s, nil, nil, nil)
	names := map[string]bool{}
	for _, def := range s.tools {
		if names[def.Name] {
			t.Errorf("tool %s registered twice", def.Name)
		}
		names[def.Name] = true
		if strings.HasPrefix(def.Name, "sax_cm") && def.InputSchema.Properties == nil {
			t.Errorf("%s has no properties", def.Name)
		}
	}
	for _, want := range []string{
		"sax_cm_machine_status", "sax_cm_machine_list", "sax_cm_machine_start", "sax_cm_machine_stop",
		"sax_cm_image_list", "sax_cm_image_pull", "sax_cm_image_rm",
		"sax_cm_ps", "sax_cm_run", "sax_cm_create", "sax_cm_start", "sax_cm_stop", "sax_cm_restart", "sax_cm_rm",
		"sax_cm_inspect", "sax_cm_logs", "sax_cm_exec",
		"sax_cm_network_list", "sax_cm_network_create", "sax_cm_network_rm",
		"sax_cm_volume_list", "sax_cm_volume_create", "sax_cm_volume_rm",
		"sax_cm_sandbox_run", "sax_cm_sandbox_list", "sax_cm_sandbox_rm",
		"sax_cmm_up", "sax_cmm_down", "sax_cmm_ps", "sax_cmm_logs", "sax_cmm_restart", "sax_cmm_stop",
		"sax_cmm_start", "sax_cmm_pull", "sax_cmm_exec", "sax_cmm_config",
	} {
		if !names[want] {
			t.Errorf("tool %s not registered", want)
		}
	}
}

func TestCMRequiredArgs(t *testing.T) {
	s, _ := newCMServer(t)
	cases := map[string]map[string]interface{}{
		"sax_cm_rm":         {},
		"sax_cm_exec":       {"container": "web"},
		"sax_cm_run":        {"image": ""},
		"sax_cm_image_rm":   {},
		"sax_cm_sandbox_rm": {"name": []interface{}{}},
		"sax_cmm_exec":      {"service": "web"},
	}
	for tool, args := range cases {
		text, isErr := call(t, s, tool, args, nil)
		if !isErr || !strings.Contains(text, "is required") {
			t.Errorf("%s(%v) = %q, want a required error", tool, args, text)
		}
	}
}

func TestCMEngineUnavailable(t *testing.T) {
	s := NewServer("sax", "test")
	registerCM(s)
	old := connectEngine
	connectEngine = func(name string) (cmEngine, error) { return nil, errors.New("machine " + name + " is not running") }
	defer func() { connectEngine = old }()
	text, isErr := call(t, s, "sax_cm_ps", map[string]interface{}{"machine": "dev"}, nil)
	if !isErr || !strings.Contains(text, "machine dev is not running") {
		t.Errorf("ps = %q", text)
	}
}

func TestCMContainerLifecycle(t *testing.T) {
	s, f := newCMServer(t)
	f.images["nginx:alpine"] = "sha256:nginx"

	var run runResult
	if text, isErr := call(t, s, "sax_cm_run", map[string]interface{}{"image": "nginx:alpine", "name": "web",
		"publish": []interface{}{"8080:80"}, "env": []interface{}{"A=1"}}, &run); isErr {
		t.Fatalf("run: %s", text)
	}
	if run.Name != "web" || run.State != "running" || run.ExitCode != nil {
		t.Errorf("run = %+v", run)
	}

	var ps []containerInfo
	call(t, s, "sax_cm_ps", map[string]interface{}{}, &ps)
	if len(ps) != 1 || ps[0].Name != "web" || len(ps[0].Ports) != 1 || ps[0].Ports[0].ContainerPort != 80 || ps[0].Ports[0].HostPort != 8080 {
		t.Fatalf("ps = %+v", ps)
	}

	var d containerDetail
	call(t, s, "sax_cm_inspect", map[string]interface{}{"container": "web"}, &d)
	if d.Name != "web" || !d.Running || d.Image != "nginx:alpine" || d.Health != "healthy" ||
		d.Networks["bridge"].IP != "172.17.0.2" || len(d.Mounts) != 1 || len(d.Ports) != 1 || d.Ports[0].HostPort != 8080 {
		t.Errorf("inspect = %+v", d)
	}

	steps := []struct {
		tool, want string
		args       map[string]interface{}
	}{
		{"sax_cm_stop", "exited", map[string]interface{}{"container": "web", "timeout": 0.0}},
		{"sax_cm_start", "running", map[string]interface{}{"container": "web"}},
		{"sax_cm_restart", "running", map[string]interface{}{"container": "web", "timeout": 3.0}},
	}
	for _, st := range steps {
		var cs containerState
		if text, isErr := call(t, s, st.tool, st.args, &cs); isErr || cs.State != st.want {
			t.Errorf("%s = %+v %s", st.tool, cs, text)
		}
	}

	if text, isErr := call(t, s, "sax_cm_rm", map[string]interface{}{"container": "web"}, nil); !isErr || !strings.Contains(text, "running") {
		t.Errorf("rm of a running container without force = %q", text)
	}
	var rm removed
	if text, isErr := call(t, s, "sax_cm_rm", map[string]interface{}{"container": "web", "force": true}, &rm); isErr || rm.Removed[0] != "web" {
		t.Errorf("rm -f = %s", text)
	}
	if f.closed == 0 {
		t.Error("engine client never closed")
	}
}

func TestCMLifecycleErrors(t *testing.T) {
	s, _ := newCMServer(t)
	for _, tool := range []string{"sax_cm_start", "sax_cm_stop", "sax_cm_restart", "sax_cm_inspect", "sax_cm_logs"} {
		if text, isErr := call(t, s, tool, map[string]interface{}{"container": "ghost"}, nil); !isErr || !strings.Contains(text, "ghost") {
			t.Errorf("%s ghost = %q", tool, text)
		}
	}
}

func TestCMPsFilters(t *testing.T) {
	s, f := newCMServer(t)
	f.add("api", "a", container.StateRunning, map[string]string{"tier": "back"})
	f.add("web", "w", container.StateRunning, map[string]string{"tier": "front"})
	f.add("old", "o", container.StateExited, map[string]string{"tier": "back"})
	cases := []struct {
		args map[string]interface{}
		want string
	}{
		{map[string]interface{}{}, "api,web"},
		{map[string]interface{}{"all": true}, "api,old,web"},
		{map[string]interface{}{"all": true, "label": []interface{}{"tier=back"}}, "api,old"},
		{map[string]interface{}{"name": "we"}, "web"},
	}
	for _, c := range cases {
		var ps []containerInfo
		call(t, s, "sax_cm_ps", c.args, &ps)
		var names []string
		for _, p := range ps {
			names = append(names, p.Name)
		}
		if got := strings.Join(names, ","); got != c.want {
			t.Errorf("ps %v = %s, want %s", c.args, got, c.want)
		}
	}
	f.failOn["list"] = errBoom
	if _, isErr := call(t, s, "sax_cm_ps", map[string]interface{}{}, nil); !isErr {
		t.Error("list failure not reported")
	}
}

func TestCMRunAttached(t *testing.T) {
	s, f := newCMServer(t)
	var run runResult
	text, isErr := call(t, s, "sax_cm_run", map[string]interface{}{"image": "alpine", "cmd": []interface{}{"echo", "hello"},
		"detach": false, "rm": true}, &run)
	if isErr {
		t.Fatalf("run: %s", text)
	}
	if run.ExitCode == nil || *run.ExitCode != 0 || run.Logs != "hello\nwarn\n" || !run.Removed {
		t.Errorf("run = %+v", run)
	}
	if !strings.Contains(strings.Join(f.log, ";"), "pull alpine") {
		t.Errorf("missing image not pulled: %v", f.log)
	}
	if len(f.containers) != 0 {
		t.Errorf("rm left %d containers", len(f.containers))
	}

	f.failOn["wait"] = errBoom
	if text, isErr := call(t, s, "sax_cm_run", map[string]interface{}{"image": "alpine", "detach": false}, nil); !isErr || !strings.Contains(text, "still running") {
		t.Errorf("wait failure = %q", text)
	}
}

func TestCMCreate(t *testing.T) {
	s, f := newCMServer(t)
	f.images["alpine"] = "sha256:a"
	var run runResult
	args := map[string]interface{}{"image": "alpine", "name": "box", "entrypoint": []interface{}{"/bin/sh"}, "network": "n1",
		"restart": "always", "label": []interface{}{"a=b"}, "volume": "/x:/y", "publish": []interface{}{"127.0.0.1:9000:90/udp", "53"},
		"pull": "never"}
	if text, isErr := call(t, s, "sax_cm_create", args, &run); isErr || run.State != "created" {
		t.Fatalf("create = %+v %s", run, text)
	}
	c := f.find("box")
	hc := c.opts.HostConfig
	if hc.NetworkMode != "n1" || hc.RestartPolicy.Name != "always" || hc.Binds[0] != "/x:/y" || len(hc.PortBindings) != 1 ||
		len(c.opts.Config.ExposedPorts) != 2 || c.opts.Config.Labels["a"] != "b" || c.opts.Config.Entrypoint[0] != "/bin/sh" {
		t.Errorf("create options = %+v %+v", c.opts.Config, hc)
	}
	if text, isErr := call(t, s, "sax_cm_create", map[string]interface{}{"image": "alpine", "name": "box"}, nil); !isErr || !strings.Contains(text, "name in use") {
		t.Errorf("duplicate name = %q", text)
	}
	if text, isErr := call(t, s, "sax_cm_create", map[string]interface{}{"image": "alpine", "pull": "sometimes"}, nil); !isErr || !strings.Contains(text, "want missing") {
		t.Errorf("bad pull = %q", text)
	}
	if text, isErr := call(t, s, "sax_cm_create", map[string]interface{}{"image": "alpine", "publish": "1:2:3:4"}, nil); !isErr {
		t.Errorf("bad publish = %q", text)
	}
}

func TestParsePublish(t *testing.T) {
	cases := []struct {
		spec, port, hostIP, hostPort string
		bad                          bool
	}{
		{spec: "80", port: "80/tcp"},
		{spec: "8080:80", port: "80/tcp", hostPort: "8080"},
		{spec: "127.0.0.1:8080:80/udp", port: "80/udp", hostIP: "127.0.0.1", hostPort: "8080"},
		{spec: "nope:1:2", bad: true},
		{spec: "x", bad: true},
		{spec: "1:2:3:4", bad: true},
	}
	for _, c := range cases {
		port, b, err := parsePublish(c.spec)
		if c.bad {
			if err == nil {
				t.Errorf("%s: no error", c.spec)
			}
			continue
		}
		ip := ""
		if b.HostIP.IsValid() {
			ip = b.HostIP.String()
		}
		if err != nil || port.String() != c.port || ip != c.hostIP || b.HostPort != c.hostPort {
			t.Errorf("%s = %v %+v %v", c.spec, port, b, err)
		}
	}
}

func TestCMPullPolicies(t *testing.T) {
	s, f := newCMServer(t)
	f.images["alpine"] = "sha256:a"
	call(t, s, "sax_cm_create", map[string]interface{}{"image": "alpine", "pull": "always"}, nil)
	if !strings.Contains(strings.Join(f.log, ";"), "pull alpine") {
		t.Errorf("pull always did not pull: %v", f.log)
	}
	f.pullErr = "no matching manifest"
	if text, isErr := call(t, s, "sax_cm_run", map[string]interface{}{"image": "ghost"}, nil); !isErr || !strings.Contains(text, "no matching manifest") {
		t.Errorf("pull stream error = %q", text)
	}
	f.failOn["pull"] = errBoom
	if text, isErr := call(t, s, "sax_cm_image_pull", map[string]interface{}{"image": "x"}, nil); !isErr || !strings.Contains(text, "boom") {
		t.Errorf("pull error = %q", text)
	}
}

func TestCMLogsBounded(t *testing.T) {
	s, f := newCMServer(t)
	c := f.add("big", "a", container.StateRunning, nil)
	c.output = strings.Repeat("x", maxOutputBytes+10)
	var logs logsResult
	call(t, s, "sax_cm_logs", map[string]interface{}{"container": "big", "lines": 1e9}, &logs)
	if !logs.Truncated || len(logs.Logs) != maxOutputBytes || logs.Lines != maxLogLines {
		t.Errorf("logs: truncated=%t len=%d lines=%d", logs.Truncated, len(logs.Logs), logs.Lines)
	}
	if got := f.log[len(f.log)-1]; got != "logs big tail=5000" {
		t.Errorf("engine asked for %q", got)
	}
	tty := f.add("tty", "a", container.StateRunning, nil)
	tty.opts.Config.Tty, tty.output = true, "raw\n"
	call(t, s, "sax_cm_logs", map[string]interface{}{"container": "tty"}, &logs)
	if logs.Logs != "raw\n" || logs.Lines != defaultLogLines || logs.Truncated {
		t.Errorf("tty logs = %+v", logs)
	}
}

func TestCMExec(t *testing.T) {
	s, f := newCMServer(t)
	f.add("web", "a", container.StateRunning, nil)
	f.add("down", "a", container.StateExited, nil)
	cases := []struct {
		cmd     []interface{}
		ctr     string
		code    int
		stdout  string
		errPart string
	}{
		{cmd: []interface{}{"echo", "hi"}, ctr: "web", stdout: "echo hi\n"},
		{cmd: []interface{}{"false"}, ctr: "web", code: 1, stdout: "false\n"},
		{cmd: []interface{}{"ls"}, ctr: "down", errPart: "not running"},
		{cmd: []interface{}{"sleep", "9"}, ctr: "web", errPart: "timed out"},
	}
	for _, c := range cases {
		var res execResult
		text, isErr := call(t, s, "sax_cm_exec", map[string]interface{}{"container": c.ctr, "cmd": c.cmd, "timeout": 1.0}, &res)
		if c.errPart != "" {
			if !isErr || !strings.Contains(text, c.errPart) {
				t.Errorf("exec %v = %q, want %q", c.cmd, text, c.errPart)
			}
			continue
		}
		if isErr || res.ExitCode != c.code || res.Stdout != c.stdout || res.Stderr != "e\n" {
			t.Errorf("exec %v = %+v %s", c.cmd, res, text)
		}
	}
}

func TestBoundedBuffer(t *testing.T) {
	b := &boundedBuffer{max: 4}
	b.Write([]byte("ab"))
	if b.String() != "ab" || b.Truncated() {
		t.Errorf("small = %q %t", b.String(), b.Truncated())
	}
	b.Write([]byte("cdef"))
	if b.String() != "cdef" || !b.Truncated() {
		t.Errorf("over = %q %t", b.String(), b.Truncated())
	}
}

func TestToolArgs(t *testing.T) {
	a := toolArgs{"s": "x", "n": 3.0, "neg": -1.0, "b": true, "list": []interface{}{"a", 1.0, "", "b"}, "empty": "", "nil": nil}
	if a.str("s") != "x" || a.integer("n", 9) != 3 || a.integer("neg", 9) != 9 || a.integer("missing", 9) != 9 {
		t.Error("str/integer")
	}
	if !a.boolean("b") || a.boolOr("missing", true) != true || a.boolOr("b", false) != true {
		t.Error("bool")
	}
	if got := strings.Join(a.strs("list"), ","); got != "a,b" {
		t.Errorf("strs list = %q", got)
	}
	if a.strs("s")[0] != "x" || a.strs("empty") != nil || a.strs("n") != nil {
		t.Error("strs scalar")
	}
	for key, want := range map[string]bool{"s": true, "empty": false, "nil": false, "missing": false, "n": true, "list": true} {
		if a.has(key) != want {
			t.Errorf("has(%s) = %t", key, !want)
		}
	}
	if a.machineName() != "default" || (toolArgs{"machine": "dev"}).machineName() != "dev" {
		t.Error("machineName")
	}
	if (toolArgs{"timeout": 1e6}).waitSeconds().Seconds() != maxRunWait {
		t.Error("waitSeconds not clamped")
	}
	if r := jsonResult(make(chan int)); !r.IsError {
		t.Error("unencodable result not an error")
	}
}

func TestLabelMap(t *testing.T) {
	if labelMap(nil) != nil {
		t.Error("nil labels")
	}
	m := labelMap([]string{"a=1", "b", "c=x=y"})
	if m["a"] != "1" || m["b"] != "" || m["c"] != "x=y" {
		t.Errorf("labels = %v", m)
	}
}
