//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/vnet"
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

func TestVnetPortRegistrar(t *testing.T) {
	t.Setenv(vnet.EnvDir, "")
	if vnetPortRegistrar(io.Discard) != nil {
		t.Fatal("registrar outside a router")
	}
	dir := t.TempDir() // a router dir, which has ports/
	if err := os.Mkdir(filepath.Join(dir, "ports"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(vnet.EnvDir, dir)
	t.Setenv(vnet.EnvIP, "10.77.0.3")
	reg := vnetPortRegistrar(io.Discard)
	reg(map[uint16]uint16{80: 32771, 443: 32772})
	if p, ok := vnet.LookupPort(dir, "10.77.0.3", 80); !ok || p != 32771 {
		t.Fatalf("80 -> %d %v", p, ok)
	}
	reg(map[uint16]uint16{80: 32780})
	if p, _ := vnet.LookupPort(dir, "10.77.0.3", 80); p != 32780 {
		t.Fatalf("moved port = %d", p)
	}
	if _, ok := vnet.LookupPort(dir, "10.77.0.3", 443); ok {
		t.Fatal("443 kept after it went away")
	}
	reg(map[uint16]uint16{})
	if _, ok := vnet.LookupPort(dir, "10.77.0.3", 80); ok {
		t.Fatal("80 kept with nothing running")
	}
}

func TestCMMNetProject(t *testing.T) {
	dir := t.TempDir()
	yaml := "services:\n  web: {image: x, ports: ['8080:80', '9000/udp']}\n  api_v2: {image: x, ports: [{target: 3000, protocol: TCP}]}\n  worker.v1: {image: x}\n"
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := cmm.Load(context.Background(), cmm.LoadOptions{WorkingDir: dir, Name: "my_shop"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COMPOSE_PROFILES", "dev")
	proj, notes, err := cmmNetProject(cmmGlobal{machine: "default"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if proj.Name != "my-shop" || proj.Router != "my-shop" || len(proj.Sessions) != 3 {
		t.Fatalf("project = %s %s %v", proj.Name, proj.Router, proj.Sessions)
	}
	if !slices.Equal(proj.Routes, []string{"api-v2.my-shop/* -> api-v2:3000", "web.my-shop/* -> web:80"}) {
		t.Fatalf("routes = %v", proj.Routes)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "worker.v1") || proj.Sessions["worker-v1"].Cmd == "" {
		t.Fatalf("notes = %v sessions %v", notes, proj.Sessions)
	}
	api := proj.Sessions["api-v2"]
	if strings.Contains(api.Cmd, " up ") || !strings.HasSuffix(api.Cmd, " _tab api_v2") || !strings.Contains(api.Cmd, "-p my_shop") || api.Env["COMPOSE_PROFILES"] != "dev" {
		t.Fatalf("app = %+v", api)
	}
	if other, _, _ := cmmNetProject(cmmGlobal{machine: "m2"}, p); other.Name != "m2-my-shop" {
		t.Fatalf("machine m2 router = %q", other.Name)
	}
	if _, _, err := proj.Plan(); err != nil { // a valid sax net project
		t.Fatalf("plan: %v", err)
	}
	// a router of that name sax cmm did not make is refused
	views := t.TempDir()
	oldDir, oldStore := cmmViewDir, cmmStore
	t.Cleanup(func() { cmmViewDir, cmmStore = oldDir, oldStore })
	cmmViewDir = func() (string, error) { return views, nil }
	store := vnet.NewStore(t.TempDir())
	cmmStore = func() vnet.Store { return store }
	r, _, err := proj.Plan()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(r); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmmNetUp(&out, cmmGlobal{machine: "default"}, p, false); err == nil || !strings.Contains(err.Error(), "not made by sax cmm") {
		t.Fatalf("foreign router: %v", err)
	}
	// marked as my_shop's: project my-shop (same router name) still may not use it
	if err := cmmNetMark("my-shop", cmmNetOwner("default", "my_shop")); err != nil {
		t.Fatal(err)
	}
	p.Name = "my-shop"
	if err := cmmNetUp(&out, cmmGlobal{machine: "default"}, p, false); err == nil || !strings.Contains(err.Error(), "not made by sax cmm") {
		t.Fatalf("colliding project: %v", err)
	}
	cmmNetDown(&out, "default", "my-shop") // not its router: left alone
	if _, err := store.Get("my-shop"); err != nil {
		t.Fatalf("router taken down by another project: %v", err)
	}
	if !cmmNetOwnedBy("my-shop", cmmNetOwner("default", "my_shop")) || cmmNetOwnedBy("my-shop", cmmNetOwner("m2", "my_shop")) {
		t.Fatal("owner check")
	}
	if dnsLabel("_A_b_") != "a-b" {
		t.Fatal(dnsLabel("_A_b_"))
	}
}
