//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/vnet"
	"github.com/compose-spec/compose-go/v2/types"
)

// cmmStore is the vnet store sax cmm net uses; tests swap it.
var cmmStore = vnetStore

// cmmNetMarker names the marker (next to the view markers) saying sax cmm
// made a router, so it only ever brings down routers of its own.
func cmmNetMarker(router string) string { return "net-" + router }

// dnsLabel turns a compose name (letters, digits, '-', '_', '.') into a
// DNS label for router, app and host names.
func dnsLabel(name string) string {
	return strings.Trim(strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(name)), "-")
}

// cmmRouterName is the router of a compose project; like view names, a
// machine other than default is part of it.
func cmmRouterName(machineName, project string) string {
	if machineName == "" || machineName == "default" {
		return dnsLabel(project)
	}
	return dnsLabel(machineName + "-" + project)
}

// cmmNetOwner is what a router's marker holds: the machine and compose
// project that made it, so two projects mapping to one router name (my_shop,
// my-shop) never take over each other's router.
func cmmNetOwner(machineName, project string) string { return machineName + "/" + project }

func cmmNetOwnedBy(router, owner string) bool {
	dir, err := cmmViewDir()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(dir, cmmNetMarker(router)))
	return err == nil && string(data) == owner
}

func cmmNetMark(router, owner string) error {
	dir, err := cmmViewDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, cmmNetMarker(router)), []byte(owner), 0o600)
}

// cmmNetProject makes a sax net project of compose project p: a router
// named after it, one app per service that ups the service and shows it as
// a view tab does (the project is brought up by sax cmm, never by the tabs,
// so they cannot race), and a gateway route <svc>.<project>/* -> <svc>:<port>
// for each service that publishes a TCP port (the first one). Notes name
// the services that get no route.
func cmmNetProject(g cmmGlobal, p *types.Project) (project, []string, error) {
	router := cmmRouterName(g.machine, p.Name)
	e := vnet.EnvFile{Router: router, Dir: p.WorkingDir, Sessions: map[string]vnet.SessionSpec{}}
	base := cmmArgv(g, p)
	env := map[string]string{}
	for _, kv := range os.Environ() { // COMPOSE_PROFILES, ... as this shell has them
		if k, v, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "COMPOSE_") {
			env[k] = v
		}
	}
	var notes []string
	for _, svc := range p.ServiceNames() {
		app := dnsLabel(svc)
		if _, dup := e.Sessions[app]; dup || app == "" {
			return project{}, nil, fmt.Errorf("service %q: no distinct vnet app name (%q)", svc, app)
		}
		tab := append(append([]string{}, base...), "_tab", svc)
		e.Sessions[app] = vnet.SessionSpec{Cwd: p.WorkingDir, Cmd: shellJoin(tab), Env: env}
		if port, ok := firstTCPPort(p.Services[svc]); ok {
			e.Routes = append(e.Routes, fmt.Sprintf("%s.%s/* -> %s:%d", app, router, app, port))
		} else {
			notes = append(notes, fmt.Sprintf("%s publishes no TCP port, so it has no route (add ports: [\"<port>\"])", svc))
		}
	}
	return project{EnvFile: e, Name: router}, notes, nil
}

// firstTCPPort is the container port of a service's first published TCP
// port.
func firstTCPPort(s types.ServiceConfig) (uint32, bool) {
	for _, p := range s.Ports {
		if p.Protocol == "" || strings.EqualFold(p.Protocol, "tcp") {
			return p.Target, true
		}
	}
	return 0, false
}

// cmmNetCommand is `sax cmm net [-a|-d]`: the project as a sax net project,
// its services at http://<svc>.<project>.localhost:7480.
func cmmNetCommand(ctx context.Context, g cmmGlobal, args []string, out io.Writer) error {
	if err := parseViewArgs(args); err != nil {
		return err
	}
	g.load.Services = nil
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return err
	}
	return cmmNetUp(out, g, p, wantsAttach(args))
}

func cmmNetUp(out io.Writer, g cmmGlobal, p *types.Project, attach bool) error {
	proj, notes, err := cmmNetProject(g, p)
	if err != nil {
		return err
	}
	s := cmmStore()
	owner := cmmNetOwner(g.machine, p.Name)
	_, getErr := s.Get(proj.Name)
	existed := getErr == nil
	if existed && !cmmNetOwnedBy(proj.Name, owner) {
		return fmt.Errorf("a sax net router named %q exists and was not made by sax cmm for this project; "+
			"bring it down or use another project name (-p)", proj.Name)
	}
	for _, n := range notes {
		fmt.Fprintln(out, "note:", n)
	}
	upErr := netUpProject(out, s, cmmSessions, proj, attach)
	if _, err := s.Get(proj.Name); upErr == nil || (err == nil && !existed) {
		// the router is ours, also when up failed after making it
		if err := cmmNetMark(proj.Name, owner); err != nil && upErr == nil {
			return err
		}
	}
	return upErr
}

// cmmNetDown brings down and removes the router sax cmm made for a
// project, if any.
func cmmNetDown(out io.Writer, machineName, project string) {
	router := cmmRouterName(machineName, project)
	if !cmmNetOwnedBy(router, cmmNetOwner(machineName, project)) {
		return
	}
	s := cmmStore()
	if _, err := s.Get(router); err == nil {
		if err := netDown(out, s, cmmSessions, router); err != nil {
			fmt.Fprintf(out, "warning: router %s: %v\n", router, err)
			return
		}
		// generated: the next --net makes it again, so no routes linger
		if err := netRemove(out, s, cmmSessions, []string{router}); err != nil {
			fmt.Fprintf(out, "warning: router %s: %v\n", router, err)
			return
		}
	}
	if err := cmmMarkView(cmmNetMarker(router), false); err != nil {
		fmt.Fprintf(out, "warning: %v\n", err)
	}
}
