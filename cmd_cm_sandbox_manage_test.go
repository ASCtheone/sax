//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/asc/sax/internal/sandbox"
)

func TestParseSandboxLogs(t *testing.T) {
	l, err := parseSandboxLogs([]string{"--machine", "dev", "-f", "--tail", "20", "box"})
	if err != nil || l.machine != "dev" || !l.follow || l.tail != 20 || l.name != "box" {
		t.Fatalf("%+v %v", l, err)
	}
	l, err = parseSandboxLogs([]string{"box"})
	if err != nil || l.machine != "default" || l.follow || l.tail != 0 {
		t.Fatalf("defaults %+v %v", l, err)
	}
	for _, bad := range [][]string{{}, {"a", "b"}, {"--tail", "-1", "a"}, {"--nope", "a"}} {
		if _, err := parseSandboxLogs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestParseSandboxPolicy(t *testing.T) {
	p, err := parseSandboxPolicy([]string{"--add", "a.test", "--add", "@npm", "--remove", "b.test", "box"})
	if err != nil || p.name != "box" || !slices.Equal(p.change.Add, []string{"a.test", "@npm"}) ||
		!slices.Equal(p.change.Remove, []string{"b.test"}) || p.change.Replace {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = parseSandboxPolicy([]string{"--set", "x.test,y.test", "box"})
	if err != nil || !p.change.Replace || !slices.Equal(p.change.Set, []string{"x.test,y.test"}) {
		t.Fatalf("set %+v %v", p, err)
	}
	p, err = parseSandboxPolicy([]string{"--set", "", "box"})
	if err != nil || !p.change.Replace || p.show() {
		t.Fatalf("deny all %+v %v", p, err)
	}
	if p, _ := parseSandboxPolicy([]string{"box"}); !p.show() {
		t.Error("no change: show")
	}
	for _, bad := range [][]string{{}, {"--set", "a", "--add", "b", "box"}, {"a", "b"}} {
		if _, err := parseSandboxPolicy(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestParseSandboxRunPresetsAndVM(t *testing.T) {
	_, project, _, env := fakeHome(t)
	r, err := parseSandboxRun([]string{"--allow-preset", "npm,github", "--allow", "x.test", "--vm", "alpine"}, project, env)
	if err != nil || !r.opts.VM || !slices.Equal(r.opts.Allow, []string{"x.test", "@npm", "@github"}) {
		t.Fatalf("%+v %v", r.opts, err)
	}
}

func TestUsageNamesThePresets(t *testing.T) {
	if !strings.Contains(strings.Join(strings.Fields(cmSandboxUsage), " "), "PRESET: "+sandbox.PresetNames()+".") {
		t.Error("the usage's preset list is out of date")
	}
}
