//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestSplitBuildMachine(t *testing.T) {
	for _, c := range []struct {
		in   []string
		name string
		rest string
		ok   bool
	}{
		{[]string{"-t", "x", "."}, "default", "-t x .", true},
		{[]string{"--machine", "dev", "."}, "dev", ".", true},
		{[]string{".", "--machine=ci", "--pull"}, "ci", ". --pull", true},
		{[]string{"--machine"}, "", "", false},
	} {
		name, rest, err := splitBuildMachine(c.in)
		if (err == nil) != c.ok || name != c.name || strings.Join(rest, " ") != c.rest {
			t.Errorf("%v = %q %v %v", c.in, name, rest, err)
		}
	}
}

func TestRunForwardingExitStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shells")
	}
	for script, want := range map[string]int{"exit 0": 0, "exit 7": 7, "kill -TERM $$": 128 + 15} {
		if got := runForwarding(exec.Command("sh", "-c", script)); got != want {
			t.Errorf("%q = %d, want %d", script, got, want)
		}
	}
}
