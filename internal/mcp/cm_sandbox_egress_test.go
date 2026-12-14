package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/sandbox"
)

// The fake engine's sax endpoints: decisions to list and the allow-list.
func (f *fakeCM) SetNetworkCredentials(context.Context, string, []sandbox.Cred) (sandbox.CAFiles, error) {
	return sandbox.CAFiles{CAFile: "/ca.pem", BundleFile: "/bundle.pem"}, nil
}

func (f *fakeCM) EgressLog(_ context.Context, network string, tail int, _ bool, each func(sandbox.Decision) error) error {
	f.mu.Lock()
	_, ok := f.networks[network]
	f.mu.Unlock()
	if !ok {
		return errors.New("network not found")
	}
	ds := []sandbox.Decision{
		{Time: time.Unix(1, 0), Action: "allow", Method: "CONNECT", Target: "a.test:443"},
		{Time: time.Unix(2, 0), Action: "deny", Method: "GET", Target: "b.test:80", Reason: "not on the allow-list"},
	}
	if tail > 0 && tail < len(ds) {
		ds = ds[len(ds)-tail:]
	}
	for _, d := range ds {
		if err := each(d); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeCM) SetEgressPolicy(_ context.Context, network, allow string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.networks[network]
	if !ok {
		return "", errors.New("network not found")
	}
	n.Options["sax.egress.allow"] = allow
	f.networks[network] = n
	return allow, nil
}

func TestCMSandboxLogsAndPolicy(t *testing.T) {
	sandboxHome(t)
	s, f := newCMServer(t)
	f.images["alpine"] = "sha256:a"
	var run sandboxRunResult
	if text, isErr := call(t, s, "sax_cm_sandbox_run", map[string]interface{}{"image": "alpine", "allow": []interface{}{"a.test"},
		"allow_preset": []interface{}{"pypi"}, "vm": true}, &run); isErr {
		t.Fatalf("run: %s", text)
	}
	if strings.Join(run.Allow, ",") != "a.test,pypi.org,files.pythonhosted.org" {
		t.Errorf("allow %v", run.Allow)
	}
	var logs sandboxLogsResult
	if text, isErr := call(t, s, "sax_cm_sandbox_logs", map[string]interface{}{"name": "sandbox-proj", "tail": 1.0}, &logs); isErr {
		t.Fatalf("logs: %s", text)
	}
	if len(logs.Decisions) != 1 || logs.Decisions[0].Action != "deny" || logs.Decisions[0].Reason == "" {
		t.Errorf("logs %+v", logs)
	}
	var pol sandboxPolicyResult
	if text, isErr := call(t, s, "sax_cm_sandbox_policy", map[string]interface{}{"name": "sandbox-proj"}, &pol); isErr || len(pol.Allow) != 3 {
		t.Fatalf("show: %s %+v", text, pol)
	}
	call(t, s, "sax_cm_sandbox_policy", map[string]interface{}{"name": "sandbox-proj", "add": []interface{}{"c.test"},
		"remove": []interface{}{"@pypi"}}, &pol)
	if strings.Join(pol.Allow, ",") != "a.test,c.test" {
		t.Errorf("add/remove %v", pol.Allow)
	}
	call(t, s, "sax_cm_sandbox_policy", map[string]interface{}{"name": "sandbox-proj", "set": []interface{}{}}, &pol)
	if len(pol.Allow) != 0 {
		t.Errorf("set [] (deny all): %v", pol.Allow)
	}
	if text, isErr := call(t, s, "sax_cm_sandbox_policy", map[string]interface{}{"name": "sandbox-proj", "set": []interface{}{"x"},
		"add": []interface{}{"y"}}, nil); !isErr || !strings.Contains(text, "set") {
		t.Errorf("set with add: %s", text)
	}
	if text, isErr := call(t, s, "sax_cm_sandbox_logs", map[string]interface{}{"name": "nope"}, nil); !isErr || !strings.Contains(text, "no sandbox") {
		t.Errorf("unknown sandbox: %s", text)
	}
}

func TestSandboxOptionsPresetsAndVM(t *testing.T) {
	sandboxHome(t)
	o, err := sandboxOptions(toolArgs{"image": "alpine", "allow_preset": []interface{}{"npm"}, "vm": true})
	if err != nil || !o.VM || len(o.Allow) != 2 {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := sandboxOptions(toolArgs{"image": "alpine", "allow_preset": []interface{}{"nope"}}); err == nil {
		t.Error("unknown preset accepted")
	}
}
