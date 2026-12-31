//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/server"
	"github.com/asc/sax/internal/vnet"
	"github.com/compose-spec/compose-go/v2/types"
)

// cmmSessions starts and stops the project views; tests swap in a fake.
var cmmSessions sessionRunner = daemonRunner{}

// cmmViewName is the sax session showing a compose project; projects of
// another machine than default carry its name too.
func cmmViewName(machineName, project string) string {
	if machineName == "" || machineName == "default" {
		return "cmm-" + project
	}
	return "cmm-" + machineName + "-" + project
}

// cmmViewDir holds a marker per view sax cmm opened, so it never adds tabs
// to, or closes, a session of the same name someone else started.
var cmmViewDir = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".sax", "cmm-views"), nil
}

func cmmOwnsView(name string) bool {
	dir, err := cmmViewDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, name))
	return err == nil
}

func cmmMarkView(name string, own bool) error {
	dir, err := cmmViewDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if !own {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

// cmmView shows project p as a sax session with one tab per service, as
// sax net up does for apps: it starts the session, or adds tabs for
// services it lacks (open tabs are left alone), and attaches if asked.
func cmmView(w io.Writer, run sessionRunner, g cmmGlobal, p *types.Project, attach bool) error {
	name := cmmViewName(g.machine, p.Name)
	tabs := make([]server.TabSpec, 0, len(p.Services))
	for _, svc := range p.ServiceNames() {
		tabs = append(tabs, cmmTab(g, p, svc))
	}
	if len(tabs) == 0 {
		return fmt.Errorf("project %s has no services to show", p.Name)
	}
	status, err := openView(run, "sax cmm", name, tabs)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVICE\tTAB")
	for _, tab := range tabs {
		fmt.Fprintf(tw, "%s\t%s\n", tab.Name, status[tab.Name])
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "session %s: one tab per service (Ctrl+S n/p or 1-9 to switch, Ctrl+S d to detach; later: sax -a %s)\n", name, name)
	if attach {
		run.Attach(name)
	}
	return nil
}

// openView adds tabs to the view who (sax cmm, sax kview) opened, or
// starts it; a session of that name it did not open is left alone.
func openView(run sessionRunner, who, name string, tabs []server.TabSpec) (map[string]string, error) {
	status := map[string]string{}
	if run.Alive(name) {
		if !cmmOwnsView(name) {
			return nil, fmt.Errorf("a session named %q already exists and was not opened by %s; rename or stop it first", name, who)
		}
		for _, tab := range tabs {
			existed, err := run.AddTab(name, tab)
			if errors.Is(err, errAddTabUnsupported) { // an older sax: start it afresh
				run.Kill(name)
				status = map[string]string{}
				break
			}
			if err != nil {
				return nil, fmt.Errorf("view %s: %w", name, err)
			}
			status[tab.Name] = map[bool]string{true: "open", false: "added"}[existed]
		}
		if len(status) == len(tabs) {
			return status, nil
		}
	}
	if err := run.LaunchTabs(name, tabs); err != nil {
		return nil, fmt.Errorf("start view %s: %w", name, err)
	}
	for _, tab := range tabs {
		status[tab.Name] = "added"
	}
	return status, cmmMarkView(name, true)
}

// cmmTab is a service's tab: a shell that runs sax cmm _tab SERVICE (its
// URLs, then its logs), so Ctrl-C leaves a shell in the project folder.
func cmmTab(g cmmGlobal, p *types.Project, svc string) server.TabSpec {
	argv := append(cmmArgv(g, p), "_tab", svc)
	env := []string{"DISABLE_AUTO_UPDATE=true"}
	for _, kv := range os.Environ() { // COMPOSE_PROFILES, COMPOSE_FILE, ... as this shell has them
		if strings.HasPrefix(kv, "COMPOSE_") {
			env = append(env, kv)
		}
	}
	return server.TabSpec{Name: svc, Cmd: []string{userShell()}, Dir: p.WorkingDir, Env: env, Input: shellJoin(argv)}
}

// cmmArgv is `sax cmm` with the flags that select project p from anywhere.
func cmmArgv(g cmmGlobal, p *types.Project) []string {
	exe, err := saxExe()
	if err != nil {
		exe = "sax"
	}
	argv := []string{exe, "cmm", "--project-directory", p.WorkingDir, "-p", p.Name, "--machine", g.machine}
	for _, f := range p.ComposeFiles {
		argv = append(argv, "-f", f)
	}
	for _, pr := range g.load.Profiles {
		argv = append(argv, "--profile", pr)
	}
	for _, e := range g.load.EnvFiles {
		if abs, err := filepath.Abs(e); err == nil {
			e = abs
		}
		argv = append(argv, "--env-file", e)
	}
	return argv
}

// cmmCloseView closes a project's view session, if sax cmm opened it.
func cmmCloseView(w io.Writer, run sessionRunner, machineName, project string) {
	name := cmmViewName(machineName, project)
	if !cmmOwnsView(name) {
		return
	}
	if run.Alive(name) {
		run.Kill(name)
		fmt.Fprintf(w, "closed view %s\n", name)
	}
	if err := cmmMarkView(name, false); err != nil {
		fmt.Fprintf(w, "warning: %v\n", err)
	}
}

// cmmViewCommand is `sax cmm view [-a|-d]`.
func cmmViewCommand(ctx context.Context, g cmmGlobal, args []string, out io.Writer) error {
	if err := parseViewArgs(args); err != nil {
		return err
	}
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return err
	}
	return cmmView(out, cmmSessions, g, p, wantsAttach(args))
}

func parseViewArgs(args []string) error {
	for _, a := range args {
		switch a {
		case "-a", "--attach", "-d", "--detach":
		default:
			return usageError{fmt.Errorf("view: unknown argument %q", a)}
		}
	}
	return nil
}

// cmmTabCommand is the hidden `sax cmm _tab SERVICE` a view tab runs.
func cmmTabCommand(ctx context.Context, g cmmGlobal, args []string, out io.Writer) error {
	if len(args) != 1 {
		return usageError{fmt.Errorf("_tab takes one service")}
	}
	// the machine may not be up yet (a restored session): wait for it
	for reported := false; ; {
		r, err := cmmRunner(ctx, g, out)
		if err == nil {
			return r.FollowService(ctx, out, args[0], vnetPortRegistrar(out))
		}
		if !errors.Is(err, errMachineDown) {
			return err
		}
		if !reported {
			fmt.Fprintf(out, "%s: %v (retrying)\n", args[0], err)
			reported = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
	}
}

// vnetPortRegistrar makes a service's published ports reachable inside the
// sax net router the tab runs in (sax net up with cm: apps): each
// <app ip>:<container port> is registered as served on
// 127.0.0.1:<host port> by this process, the way the shim registers an
// app's listeners. The gateway routes and the router's other apps then
// reach the service by name. Outside a router it does nothing; entries
// lapse when this process exits.
func vnetPortRegistrar(out io.Writer) func(map[uint16]uint16) {
	dir, ip := os.Getenv(vnet.EnvDir), os.Getenv(vnet.EnvIP)
	if dir == "" || ip == "" {
		return nil
	}
	registered := map[uint16]bool{}
	return func(ports map[uint16]uint16) {
		for cport := range registered {
			if _, ok := ports[cport]; !ok {
				vnet.UnregisterPort(dir, ip, int(cport))
				delete(registered, cport)
			}
		}
		for cport, hport := range ports {
			if err := vnet.RegisterPort(dir, ip, int(cport), int(hport), os.Getpid()); err != nil {
				fmt.Fprintf(out, "vnet: register %s:%d: %v\n", ip, cport, err)
				continue
			}
			registered[cport] = true
		}
	}
}
