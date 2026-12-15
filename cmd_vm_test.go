//go:build !sax_core && !sax_term && !sax_cm

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVMStatusLinux(t *testing.T) {
	dir := t.TempDir()
	for _, f := range vmRuntimeFiles {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shim := func(string) (string, error) { return "/usr/bin/containerd-shim-saxvm-v1", nil }
	var out bytes.Buffer
	if code := vmStatus("linux", []string{t.TempDir(), dir}, shim, &out); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	for _, f := range append(vmRuntimeFiles, "/usr/bin/containerd-shim-saxvm-v1") {
		if !strings.Contains(out.String(), f) {
			t.Errorf("status lacks %s:\n%s", f, out.String())
		}
	}
	if strings.Contains(out.String(), "missing") {
		t.Errorf("reports missing files:\n%s", out.String())
	}
}

func TestVMStatusLinuxMissing(t *testing.T) {
	noShim := func(string) (string, error) { return "", errors.New("not found") }
	var out bytes.Buffer
	if code := vmStatus("linux", []string{t.TempDir()}, noShim, &out); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if got := strings.Count(out.String(), "missing"); got != len(vmRuntimeFiles)+1 {
		t.Errorf("%d missing, want %d:\n%s", got, len(vmRuntimeFiles)+1, out.String())
	}
	if !strings.Contains(out.String(), "sax-vm package") {
		t.Errorf("no install hint:\n%s", out.String())
	}
}

func TestVMStatusOtherOS(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		var out bytes.Buffer
		if code := vmStatus(goos, nil, nil, &out); code != 0 || !strings.Contains(out.String(), "inside the machine") {
			t.Errorf("%s: exit %d, %q", goos, code, out.String())
		}
	}
}

func TestDoVM(t *testing.T) {
	tests := []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"version"}, 0, "sax vm " + version},
		{[]string{"--help"}, 0, "usage: sax vm"},
		{[]string{"frob"}, 2, `unknown command "frob"`},
	}
	for _, tt := range tests {
		var out, errOut bytes.Buffer
		code := doVM(tt.args, &out, &errOut)
		if code != tt.code || !strings.Contains(out.String()+errOut.String(), tt.out) {
			t.Errorf("%q: exit %d, %q %q", tt.args, code, out.String(), errOut.String())
		}
	}
}
