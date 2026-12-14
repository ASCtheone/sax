package sandbox

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func detachedSandbox(t *testing.T, f *fakeEngine, allow ...string) {
	t.Helper()
	f.images["alpine"] = true
	o := baseOptions()
	o.Detach, o.Allow = true, allow
	if _, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

func TestLogs(t *testing.T) {
	f := newFake()
	detachedSandbox(t, f, "a.test")
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	f.decisions = []Decision{{Time: at, Action: "allow", Method: "CONNECT", Target: "a.test:443"},
		{Time: at, Action: "deny", Method: "GET", Target: "b.test:80", Reason: "not on the allow-list"}}
	var out bytes.Buffer
	if err := Logs(context.Background(), f, "sb", 5, false, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "allow") || !strings.Contains(lines[1], "b.test:80  (not on the allow-list)") || f.logTail != 5 {
		t.Fatalf("%q tail %d", out.String(), f.logTail)
	}
	if err := Logs(context.Background(), f, "nope", 0, false, &out); err == nil {
		t.Error("no such sandbox")
	}
}

func TestUpdatePolicy(t *testing.T) {
	f := newFake()
	detachedSandbox(t, f, "a.test", "b.test")
	ctx := context.Background()
	got, err := Policy(ctx, f, "sb")
	if err != nil || !slices.Equal(got, []string{"a.test", "b.test"}) {
		t.Fatalf("policy %v %v", got, err)
	}
	res, err := UpdatePolicy(ctx, f, "sb", PolicyChange{Add: []string{"c.test", "@pypi"}, Remove: []string{"A.test."}})
	if err != nil || f.policySet != "b.test,c.test,pypi.org,files.pythonhosted.org" || len(res.Allow) != 4 {
		t.Fatalf("add/remove: %v %q %v", res, f.policySet, err)
	}
	// a preset with one host already gone still comes off
	if _, err := UpdatePolicy(ctx, f, "sb", PolicyChange{Remove: []string{"pypi.org"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdatePolicy(ctx, f, "sb", PolicyChange{Remove: []string{"@pypi"}}); err != nil || f.policySet != "b.test,c.test" {
		t.Fatalf("partial preset: %q %v", f.policySet, err)
	}
	res, err = UpdatePolicy(ctx, f, "sb", PolicyChange{Set: []string{"only.test"}, Replace: true})
	if err != nil || f.policySet != "only.test" || !slices.Equal(res.Allow, []string{"only.test"}) {
		t.Fatalf("set: %v %v", res, err)
	}
	if _, err := UpdatePolicy(ctx, f, "sb", PolicyChange{Set: []string{}, Replace: true}); err != nil || f.policySet != "" {
		t.Fatalf("deny all: %q %v", f.policySet, err)
	}
	if _, err := UpdatePolicy(ctx, f, "sb", PolicyChange{Remove: []string{"x.test"}}); err == nil {
		t.Error("removing a rule that isn't there")
	}
	if _, err := UpdatePolicy(ctx, f, "sb", PolicyChange{Add: []string{"@nope"}}); err == nil {
		t.Error("unknown preset")
	}
	// the engine keeps credential hosts: reported as kept
	f.keep = "cred.test"
	f.networks["sax-sandbox-sb"].Options[OptEgressAllow] = "x.test cred.test"
	res, err = UpdatePolicy(ctx, f, "sb", PolicyChange{Remove: []string{"cred.test"}})
	if err != nil || !slices.Equal(res.Kept, []string{"cred.test"}) || !slices.Equal(res.Allow, []string{"x.test", "cred.test"}) {
		t.Fatalf("kept: %+v %v", res, err)
	}
	if _, err := Policy(ctx, f, "nope"); err == nil {
		t.Error("no such sandbox")
	}
}

// A network of the sandbox's name that sax didn't make is left alone.
func TestPolicyNotSandbox(t *testing.T) {
	f := newFake()
	detachedSandbox(t, f)
	n := f.networks["sax-sandbox-sb"]
	n.Labels = map[string]string{}
	f.networks["sax-sandbox-sb"] = n
	if _, err := Policy(context.Background(), f, "sb"); !errors.Is(err, ErrNotSandbox) {
		t.Errorf("%v", err)
	}
}

func TestRunPresetsAndVM(t *testing.T) {
	f := newFake()
	f.images["alpine"] = true
	o := baseOptions()
	o.Detach, o.VM = true, true
	o.Allow = []string{"x.test", "@npm"}
	if _, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := f.networks["sax-sandbox-sb"].Options[OptEgressAllow]; got != "x.test,registry.npmjs.org,registry.yarnpkg.com" {
		t.Errorf("allow %q", got)
	}
	if iso := f.containers["sb"].HostConfig.Isolation; iso != "vm" {
		t.Errorf("isolation %q", iso)
	}
	o.Name, o.Allow = "sb2", []string{"@nope"}
	if _, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Error("unknown preset accepted")
	}
}
