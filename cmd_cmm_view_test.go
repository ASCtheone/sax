package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asc/sax/internal/cmm"
)

func TestCMMView(t *testing.T) {
	views := t.TempDir()
	old := cmmViewDir
	cmmViewDir = func() (string, error) { return views, nil }
	t.Cleanup(func() { cmmViewDir = old })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web: {image: nginx}\n  db: {image: postgres}\n  tool: {image: x, profiles: [dev]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := cmmGlobal{load: cmm.LoadOptions{WorkingDir: dir, Name: "shop", EnvFiles: []string{"rel.env"}}, machine: "default"}
	p, err := cmm.Load(context.Background(), cmm.LoadOptions{WorkingDir: dir, Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	run := newFakeRunner()
	var out bytes.Buffer
	if err := cmmView(&out, run, g, p, true); err != nil {
		t.Fatal(err)
	}
	tabs := run.tabs["cmm-shop"]
	names := []string{}
	for _, tab := range tabs {
		names = append(names, tab.Name)
	}
	if !slices.Equal(names, []string{"db", "web"}) || !slices.Equal(run.attached, []string{"cmm-shop"}) {
		t.Fatalf("tabs %v attached %v", names, run.attached)
	}
	in := tabs[1].Input
	for _, want := range []string{" cmm --project-directory " + dir, " -p shop ", " --machine default ", " -f " + filepath.Join(dir, "compose.yaml"), "--env-file " + filepath.Join(mustGetwd(t), "rel.env"), " _tab web"} {
		if !strings.Contains(in, want) {
			t.Errorf("tab input %q lacks %q", in, want)
		}
	}
	if tabs[1].Dir != dir || !strings.Contains(out.String(), "session cmm-shop") {
		t.Fatalf("dir %q out %s", tabs[1].Dir, out.String())
	}
	// again: open tabs stay, nothing relaunched
	out.Reset()
	if err := cmmView(&out, run, g, p, false); err != nil {
		t.Fatal(err)
	}
	if len(run.tabs["cmm-shop"]) != 2 || !strings.Contains(out.String(), "web      open") {
		t.Fatalf("second view: %d tabs, %s", len(run.tabs["cmm-shop"]), out.String())
	}
	cmmCloseView(&out, run, "default", "shop")
	cmmCloseView(&out, run, "default", "shop")
	if !slices.Equal(run.killed, []string{"cmm-shop"}) {
		t.Fatalf("killed %v", run.killed)
	}
	// a session of that name sax cmm did not open: never used or closed
	run.alive["cmm-shop"] = true
	if err := cmmView(&out, run, g, p, false); err == nil || !strings.Contains(err.Error(), "not opened by sax cmm") {
		t.Fatalf("foreign session: %v", err)
	}
	cmmCloseView(&out, run, "default", "shop")
	if len(run.killed) != 1 {
		t.Fatalf("closed a foreign session: %v", run.killed)
	}
	// another machine gets its own view
	g.machine = "m2"
	if err := cmmView(&out, run, g, p, false); err != nil || len(run.tabs["cmm-m2-shop"]) != 2 {
		t.Fatalf("m2 view: %v %v", err, run.tabs["cmm-m2-shop"])
	}
	// an older sax that cannot add tabs: the view is started afresh
	run.addTabErr = errAddTabUnsupported
	if err := cmmView(&out, run, g, p, false); err != nil || !slices.Contains(run.killed, "cmm-m2-shop") {
		t.Fatalf("old session: %v killed %v", err, run.killed)
	}
	if err := parseViewArgs([]string{"-a", "--detach"}); err != nil {
		t.Fatal(err)
	}
	if err := parseViewArgs([]string{"web"}); err == nil {
		t.Fatal("view web accepted")
	}
	var errOut bytes.Buffer
	if code := runCMM([]string{"--project-directory", dir, "_tab"}, &out, &errOut); code != 2 {
		t.Fatalf("_tab without a service: %d", code)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}
