package sandbox

import (
	"slices"
	"strings"
	"testing"
)

func TestExpandRules(t *testing.T) {
	got, err := ExpandRules([]string{"example.com", "@npm, @github", "@npm"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"example.com", "registry.npmjs.org", "github.com", "*.githubusercontent.com"} {
		if !slices.Contains(got, want) {
			t.Errorf("lacks %s: %v", want, got)
		}
	}
	seen := map[string]bool{}
	for _, r := range got {
		if seen[r] {
			t.Errorf("%s twice", r)
		}
		seen[r] = true
	}
	if _, err := ExpandRules([]string{"@nope"}); err == nil || !strings.Contains(err.Error(), "npm") {
		t.Errorf("unknown preset: %v", err)
	}
	if got, _ := ExpandRules(nil); len(got) != 0 {
		t.Errorf("nil: %v", got)
	}
}

func TestPresetsAreValidRules(t *testing.T) {
	for name, rules := range Presets {
		if len(rules) == 0 {
			t.Errorf("%s is empty", name)
		}
		for _, r := range rules {
			if strings.ContainsAny(r, " /") || r == "*" {
				t.Errorf("%s: odd rule %q", name, r)
			}
		}
	}
	if !strings.Contains(PresetNames(), "pypi") {
		t.Errorf("names %q", PresetNames())
	}
}

func TestPresetFlag(t *testing.T) {
	if got := PresetRules([]string{"npm,pypi", " go "}); !slices.Equal(got, []string{"@npm", "@pypi", "@go"}) {
		t.Errorf("%v", got)
	}
}
