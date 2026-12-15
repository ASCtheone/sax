//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/asc/sax/internal/ipc"
	"github.com/asc/sax/internal/vnet"
)

const netUsage = `usage: sax net                                 list routers
       sax net create <router> [--subnet CIDR] [--domain D]
       sax net rm <router>
       sax net inspect <router>
       sax net map <router> <pattern> <target>   append a rule (first match wins)
       sax net unmap <router> <pattern>
       sax net projects                          projects of ./.sax.lan and ~/.sax.net
       sax net project add|set|rm|show <name>    manage projects in ~/.sax.net (sax net project help)
       sax net project app|route|port add|rm ... apps with their command, routes and ports
       sax net check [project] [-f file]         validate env files (default: ./.sax.lan, ~/.sax.net)
       sax net up [project] [-f file] [-d]       run the apps as tabs of session <router> and attach
                                                 (default: ./.sax.lan, else the ~/.sax.net project
                                                 whose dir contains this folder)
                                                 (-d: stay detached; sax -a <router> later,
                                                 or one app alone: sax -a <router>.<app>)
       sax net down <router|project> | -f <file> stop a router's sessions
       sax net restart [project] [app...] [-f]   stop apps (their whole process tree) and start them
                                                 fresh from the file; -f then follows their logs
       sax net logs [project] [app...] [-f] [-n N|all] [--no-color]
                                                 apps' output, "api | ..." (-f: follow; default:
                                                 this folder's project, last 100 lines per app)
       sax net publish <router> <host-port> <target>
                                                 forward 127.0.0.1:<host-port> into the router
       sax net unpublish <router> <host-port>
       sax net gateway [--port N]                run the HTTP router (normally auto-started)
       sax net register [domain...]              one sudo: http://<host>.lan in browsers (default: lan)
       sax net unregister [domain...]
       sax -x <name> --net <router>[:<host>] [--ip A] <cmd...>
                                                 run a session inside a router

~/.sax.net holds several projects, each with the keys of a .sax.lan (router
defaults to the project name; dir: is the base of relative cwds):
       projects:
         dev1: { dir: ~/code/dev1, sessions: { api: { cwd: api, cmd: npm start } } }
         dev2: { dir: ~/code/dev2, sessions: { ... }, routes: [ ... ] }

from the host: http://<host>.localhost:7480, or http://<host> after sax net register (HTTP
routes; <host> is the route's name, e.g. bob.lan), and published ports

rules: bob/api/* -> api:3200       HTTP route on bob.<domain> (default lan), path forwarded
       bob.lan/api/* -> api:3200   the same with the hostname written out
       db.lan:5432   -> db:5432    TCP mapping (no proxy)
       bob.lan       -> api:3200   TCP mapping on port 80`

// Every command that takes a router also takes a project name (of
// ./.sax.lan, ~/.sax.net, or the file a router was brought up from), so
// they all work from any folder.

// netFlagsWithValue are the sax net flags that consume the next argument.
var netFlagsWithValue = map[string]bool{"--subnet": true, "--domain": true, "-f": true, "--port": true, "--addr": true, "-n": true}

func vnetRoot() string { return filepath.Join(filepath.Dir(ipc.SessionsDir()), "vnet") }

func vnetStore() vnet.Store { return vnet.NewStore(vnetRoot()) }

func ipcSessionAlive(name string) bool { return ipc.IsSessionAlive(name) }

// doNet dispatches `sax net <command>`.
func doNet(args []string) {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}
	pos := netPositional(args)
	if followCommands[sub] {
		pos = followPositional(args)
	}

	var err error
	switch sub {
	case "", "ls", "list":
		err = netList(os.Stdout, vnetStore())
	case "create":
		err = netCreate(os.Stdout, vnetStore(), pos, flagValue(args, "--subnet"), flagValue(args, "--domain"))
	case "rm", "remove":
		if pos, err = routerArg(vnetStore(), pos); err == nil {
			err = netRemove(os.Stdout, vnetStore(), daemonRunner{}, pos)
		}
	case "inspect", "show":
		if pos, err = routerArg(vnetStore(), pos); err == nil {
			err = netInspect(os.Stdout, vnetStore(), pos)
		}
	case "map":
		if err = netMap(os.Stdout, vnetStore(), pos); err == nil {
			err = ensureGateway(os.Stdout, vnetStore(), daemonRunner{})
		}
	case "unmap":
		err = netUnmap(os.Stdout, vnetStore(), pos)
	case "check":
		err = netCheck(os.Stdout, refFromArgs(pos, flagValue(args, "-f")))
	case "logs":
		var o logOpts
		if o, err = logOptsFromArgs(args); err == nil {
			err = netLogs(os.Stdout, vnetStore(), daemonRunner{}, pos, o)
		}
	case "restart":
		var o logOpts
		if o, err = logOptsFromArgs(args); err == nil {
			err = netRestart(os.Stdout, vnetStore(), daemonRunner{}, pos, o)
		}
	case "project", "proj":
		err = netProject(os.Stdout, daemonRunner{}, args)
	case "projects":
		dir, _ := os.Getwd()
		err = netProjects(os.Stdout, daemonRunner{}, dir)
	case "publish":
		err = netPublish(os.Stdout, vnetStore(), daemonRunner{}, pos)
	case "unpublish":
		err = netUnpublish(os.Stdout, vnetStore(), pos)
	case "gateway":
		err = doNetGateway(args)
	case "register":
		err = netRegister(os.Stdout, vnetStore(), daemonRunner{}, pos)
	case "unregister":
		err = netUnregister(os.Stdout, vnetStore(), pos)
	case "up":
		err = netUp(os.Stdout, vnetStore(), daemonRunner{}, refFromArgs(pos, flagValue(args, "-f")), wantsAttach(args))
	case "down":
		var router string
		if router, err = routerFromArgs(vnetStore(), refFromArgs(pos, flagValue(args, "-f"))); err == nil {
			err = netDown(os.Stdout, vnetStore(), daemonRunner{}, router)
		}
	case "help", "-h", "--help":
		fmt.Println(netUsage)
	default:
		err = fmt.Errorf("unknown command %q\n%s", sub, netUsage)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "sax net: %v\n", err)
		os.Exit(1)
	}
}

// routerArg maps a project name in pos[0] to its router, so router commands
// take project names too.
func routerArg(s vnet.Store, pos []string) ([]string, error) {
	if len(pos) == 0 {
		return pos, nil
	}
	r, err := routerFor(s, pos[0])
	if err != nil {
		return nil, err
	}
	return append([]string{r}, pos[1:]...), nil
}

// followCommands use -f for --follow (a switch) instead of -f <file>.
var followCommands = map[string]bool{"logs": true, "restart": true}

// followPositional is netPositional for followCommands: -f takes no value.
func followPositional(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] != "-f" && netFlagsWithValue[args[i]] {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "-") && args[i] != "->" {
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// netPositional returns args with flags (and their values) removed.
func netPositional(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if netFlagsWithValue[args[i]] {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "-") && args[i] != "->" {
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func requireArgs(pos []string, n int, usage string) error {
	if len(pos) < n {
		return fmt.Errorf("usage: sax net %s", usage)
	}
	return nil
}

func netList(w io.Writer, s vnet.Store) error {
	routers, err := s.List()
	if err != nil {
		return err
	}
	if len(routers) == 0 {
		fmt.Fprintln(w, "no routers (create one with: sax net create <name>)")
		fmt.Fprintln(w, registrationStatus(s))
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ROUTER\tSUBNET\tDOMAIN\tSESSIONS\tRULES")
	for _, r := range routers {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\n", r.Name, r.Subnet, dash(r.Domain), len(r.Sessions), len(r.Rules))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "\n%s\n", registrationStatus(s))
	return nil
}

func netCreate(w io.Writer, s vnet.Store, pos []string, subnet, domain string) error {
	if err := requireArgs(pos, 1, "create <router> [--subnet CIDR] [--domain D]"); err != nil {
		return err
	}
	if subnet == "" {
		routers, err := s.List()
		if err != nil {
			return err
		}
		if subnet, err = vnet.PickSubnet(routers); err != nil {
			return err
		}
	}
	r, err := vnet.NewRouter(pos[0], subnet, domain)
	if err != nil {
		return err
	}
	if err := s.Create(r); err != nil {
		return err
	}
	fmt.Fprintf(w, "router %s created (%s)\n", r.Name, r.Subnet)
	warnHostOverlap(w, r.Subnet)
	return nil
}

func netRemove(w io.Writer, s vnet.Store, run sessionRunner, pos []string) error {
	if err := requireArgs(pos, 1, "rm <router>"); err != nil {
		return err
	}
	r, err := s.Get(pos[0])
	if err != nil {
		return err
	}
	if alive := runningOwners(r, run); len(alive) > 0 {
		return fmt.Errorf("router %s still has running sessions %v (sax net down %s first)", r.Name, alive, r.Name)
	}
	if err := s.Remove(pos[0]); err != nil {
		return err
	}
	fmt.Fprintf(w, "router %s removed\n", pos[0])
	return nil
}

func netInspect(w io.Writer, s vnet.Store, pos []string) error {
	if err := requireArgs(pos, 1, "inspect <router>"); err != nil {
		return err
	}
	r, err := s.Get(pos[0])
	if err != nil {
		return err
	}
	_, warnings := r.Tables()
	printRouter(w, r, warnings)
	printHostURLs(w, s, r)
	fmt.Fprintf(w, "\nstate: %s\n", s.RouterDir(r.Name))
	return nil
}

// ruleFromArgs accepts `<pattern> <target>`, `<pattern> -> <target>` or a
// single quoted "pattern -> target".
func ruleFromArgs(args []string) (string, error) {
	switch {
	case len(args) == 1 && strings.Contains(args[0], "->"):
		return args[0], nil
	case len(args) == 2:
		return args[0] + " -> " + args[1], nil
	case len(args) == 3 && args[1] == "->":
		return args[0] + " -> " + args[2], nil
	}
	return "", fmt.Errorf("usage: sax net map <router> <pattern> <target>")
}

func netMap(w io.Writer, s vnet.Store, pos []string) error {
	if err := requireArgs(pos, 2, "map <router> <pattern> <target>"); err != nil {
		return err
	}
	raw, err := ruleFromArgs(pos[1:])
	if err != nil {
		return err
	}
	r, err := s.Update(pos[0], func(r vnet.Router) (vnet.Router, error) { return r.WithRule(raw) })
	if err != nil {
		return err
	}
	added := r.Rules[len(r.Rules)-1]
	fmt.Fprintf(w, "rule %d: %s\n", len(r.Rules), added)
	_, warnings := r.Tables()
	printWarnings(w, warningsAbout(warnings, added))
	return nil
}

func netUnmap(w io.Writer, s vnet.Store, pos []string) error {
	if err := requireArgs(pos, 2, "unmap <router> <pattern>"); err != nil {
		return err
	}
	if _, err := s.Update(pos[0], func(r vnet.Router) (vnet.Router, error) { return r.WithoutRule(pos[1]) }); err != nil {
		return err
	}
	fmt.Fprintf(w, "rule %s removed from %s\n", pos[1], pos[0])
	return nil
}

// netCheck validates a project (by name), every project of a file (-f), or
// every project of ./.sax.lan and ~/.sax.net.
func netCheck(w io.Writer, ref projectRef) error {
	var projects []project
	switch {
	case ref.Name != "":
		p, err := resolveProject(ref)
		if err != nil {
			return err
		}
		projects = append(projects, p)
	default:
		var configs []vnet.Config
		if ref.File != "" {
			c, err := loadConfig(ref.File)
			if err != nil {
				return err
			}
			configs = append(configs, c)
		} else {
			var err error
			if configs, err = configsFor(ref.Dir); err != nil {
				return err
			}
			if len(configs) == 0 {
				_, err := resolveProject(ref) // for its "nothing here" message
				return err
			}
		}
		for _, c := range configs {
			for _, name := range c.Names() {
				e, _ := c.Project(name)
				projects = append(projects, project{EnvFile: e, Name: name, Source: c.Path, Multi: c.Multi})
			}
		}
	}

	for i, p := range projects {
		if i > 0 {
			fmt.Fprintln(w)
		}
		r, warnings, err := p.Plan()
		if err != nil {
			return fmt.Errorf("%s: %w", p.label(), err)
		}
		printRouter(w, r, warnings)
		warnHostOverlap(w, r.Subnet)
		fmt.Fprintf(w, "\n%s: ok\n", p.label())
	}
	return nil
}

func printRouter(w io.Writer, r vnet.Router, warnings []string) {
	fmt.Fprintf(w, "router %s  subnet %s  domain %s\n", r.Name, r.Subnet, dash(r.Domain))

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\nSESSION\tIP")
	for _, name := range r.SortedSessions() {
		fmt.Fprintf(tw, "%s\t%s\n", name, r.Sessions[name])
	}
	if len(r.Sessions) == 0 {
		fmt.Fprintln(tw, "-\t-")
	}

	fmt.Fprintln(tw, "\n#\tRULE\tKIND\tVIP")
	rules, _ := r.ParsedRules()
	for i, rule := range rules {
		kind := "tcp"
		if rule.Kind == vnet.KindHTTP {
			kind = "http"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", i+1, rule, kind, r.VIPs[rule.Host])
	}
	if len(rules) == 0 {
		fmt.Fprintln(tw, "-\t-\t-\t-")
	}
	_ = tw.Flush()
	fmt.Fprintf(w, "\nbanner: %s\n", bannerSummary(r.Banner))
	printWarnings(w, warnings)
}

// bannerSummary describes a router's page banner for inspect/check.
func bannerSummary(b vnet.Banner) string {
	switch {
	case b.Off:
		return "off"
	case b.File != "":
		return "file " + b.File
	case b.HTML != "":
		return "custom html"
	case b.Text != "":
		return fmt.Sprintf("text %q", b.Text)
	}
	return "default (branch · commit · worktree · router › app)"
}

// warningsAbout keeps the warnings that mention rule, so `map` reports only
// what the new rule caused instead of every pending warning.
func warningsAbout(warnings []string, rule string) []string {
	var out []string
	for _, msg := range warnings {
		if strings.Contains(msg, fmt.Sprintf("%q", rule)) {
			out = append(out, msg)
		}
	}
	return out
}

func printWarnings(w io.Writer, warnings []string) {
	for _, msg := range warnings {
		fmt.Fprintf(w, "warning: %s\n", msg)
	}
}

func warnHostOverlap(w io.Writer, subnet string) {
	p, err := vnet.ParseSubnet(subnet)
	if err != nil {
		return
	}
	for _, h := range vnet.HostOverlaps(p) {
		fmt.Fprintf(w, "warning: %s overlaps host network %s; sessions in this router cannot reach those real hosts\n", subnet, h)
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
