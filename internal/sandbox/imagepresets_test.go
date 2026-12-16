package sandbox

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/asc/sax/internal/agentimage"
)

func imageFake(label string) *fakeEngine {
	f := newFake()
	f.images["sax-agent/web"] = true
	f.labels = map[string]map[string]string{"sax-agent/web": {agentimage.PresetsLabel: label}}
	return f
}

func runImage(t *testing.T, f *fakeEngine, allow ...string) error {
	t.Helper()
	o := baseOptions()
	o.Image, o.Allow, o.Detach = "sax-agent/web", allow, true
	_, err := Run(context.Background(), f, o, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	return err
}

func TestRunAllowsTheImagePresets(t *testing.T) {
	f := imageFake("npm,anthropic")
	if err := runImage(t, f, "example.com", "@image"); err != nil {
		t.Fatal(err)
	}
	got := f.networks["sax-sandbox-sb"].Options[OptEgressAllow]
	if got != "example.com,registry.npmjs.org,registry.yarnpkg.com,api.anthropic.com" {
		t.Errorf("allow = %s", got)
	}
	// --allow-preset image says the same
	f = imageFake("pypi")
	if err := runImage(t, f, PresetRules([]string{"image"})...); err != nil {
		t.Fatal(err)
	}
	if got := f.networks["sax-sandbox-sb"].Options[OptEgressAllow]; got != "pypi.org,files.pythonhosted.org" {
		t.Errorf("allow = %s", got)
	}
}

func TestRunImagePresetsRefusals(t *testing.T) {
	for _, tc := range []struct{ name, label, want string }{
		{"no label", "", "has no " + agentimage.PresetsLabel},
		{"a host, not a preset", "npm,evil.example.com", `names "evil.example.com"`},
		{"everything", "*", `names "*"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := imageFake(tc.label)
			err := runImage(t, f, "@image")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if len(f.containers) != 0 || len(f.networks) != 0 {
				t.Error("created a sandbox anyway")
			}
		})
	}
	// an image the engine has no labels for at all
	f := newFake()
	f.images["sax-agent/web"] = true
	if err := runImage(t, f, "@image"); err == nil || !strings.Contains(err.Error(), "has no") {
		t.Errorf("no config: %v", err)
	}
}

func TestRunWithoutImageRuleIgnoresLabels(t *testing.T) {
	f := imageFake("*") // a bad label matters only when asked for
	if err := runImage(t, f, "example.com"); err != nil {
		t.Fatal(err)
	}
	if got := f.networks["sax-sandbox-sb"].Options[OptEgressAllow]; got != "example.com" {
		t.Errorf("allow = %s", got)
	}
}

func TestExpandRulesKeepsImageRule(t *testing.T) {
	got, err := ExpandRules([]string{"@IMAGE,example.com", "@image"})
	if err != nil || strings.Join(got, ",") != "@image,example.com" {
		t.Errorf("= %v, %v", got, err)
	}
}

func TestPolicyRefusesImageRule(t *testing.T) {
	f := imageFake("npm")
	if err := runImage(t, f, "example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdatePolicy(context.Background(), f, "sb", PolicyChange{Add: []string{"a.test"}}); err != nil {
		t.Fatalf("a plain change: %v", err)
	}
	for _, c := range []PolicyChange{{Add: []string{"@image"}}, {Replace: true, Set: []string{"@image"}}, {Remove: []string{"@image"}}} {
		if _, err := UpdatePolicy(context.Background(), f, "sb", c); err != errImageRuleInPolicy {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestNewPresets(t *testing.T) {
	for _, p := range []string{"google", "copilot"} {
		hosts, err := ExpandRules([]string{"@" + p})
		if err != nil || len(hosts) == 0 {
			t.Errorf("%s: %v %v", p, hosts, err)
		}
	}
	// every preset an agent image can label is one the sandbox knows
	for _, c := range agentimage.Catalog() {
		for _, p := range c.Presets {
			if _, ok := Presets[p]; !ok {
				t.Errorf("%s needs preset %s, which sandboxes don't have", c.Name, p)
			}
		}
	}
}
