package main

import (
	"os"
	"path/filepath"

	"bytes"
	"github.com/asc/sax/engine/build"
	"strings"
	"testing"
)

func TestSplitAddrAndRun(t *testing.T) {
	addr, rest := splitAddr([]string{"--addr", "unix:///a", "-t", "x", "."})
	if addr != "unix:///a" || strings.Join(rest, " ") != "-t x ." {
		t.Fatalf("split = %q %v", addr, rest)
	}
	if addr, _ := splitAddr([]string{"--addr=unix:///b", "."}); addr != "unix:///b" {
		t.Fatalf("addr= %q", addr)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"."}, &out, &errOut); code != 125 || !strings.Contains(errOut.String(), "--addr") {
		t.Fatalf("no addr = %d %s", code, errOut.String())
	}
	errOut.Reset()
	if code := run([]string{"--addr", "unix:///x", "--bogus", "."}, &out, &errOut); code != 125 {
		t.Fatalf("bad flag = %d", code)
	}
	errOut.Reset()
	if code := run([]string{"--addr", "unix:///x", t.TempDir() + "/missing"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "failed to build") {
		t.Fatalf("bad context = %d %s", code, errOut.String())
	}
}

func TestFinish(t *testing.T) {
	iid := filepath.Join(t.TempDir(), "iid")
	var out, errOut bytes.Buffer
	res := build.Result{ImageID: "sha256:abc", Warnings: []string{"JSONArgsRecommended: use JSON (line 3)", "two"}}
	if code := finish(build.Command{Quiet: true, IIDFile: iid}, res, &out, &errOut); code != 0 {
		t.Fatalf("code %d", code)
	}
	if b, _ := os.ReadFile(iid); string(b) != "sha256:abc" || out.String() != "sha256:abc\n" || errOut.Len() != 0 {
		t.Fatalf("quiet: iid=%q out=%q err=%q", b, out.String(), errOut.String())
	}
	out.Reset()
	finish(build.Command{}, res, &out, &errOut)
	if !strings.Contains(errOut.String(), "2 warnings found") || !strings.Contains(errOut.String(), "- two") || out.Len() != 0 {
		t.Fatalf("warnings = %q", errOut.String())
	}
	if code := finish(build.Command{IIDFile: filepath.Join(iid, "x")}, build.Result{}, &out, &errOut); code != 1 {
		t.Fatalf("bad iidfile = %d", code)
	}
}
