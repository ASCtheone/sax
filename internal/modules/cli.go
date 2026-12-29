package modules

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/asc/sax/internal/updater"
)

// VersionFlag makes a sax binary print only its version: how sxp reads a
// module's version.
const VersionFlag = "--module-version"

// Env is what the plugin command needs from the running core.
type Env struct {
	Version string          // the core's version
	Builtin map[string]bool // modules compiled into the core
	Exe     string          // the core's executable, "" if unknown
	Getenv  func(string) string
	// Latest is the newest release's version; nil or an error leaves the
	// column out.
	Latest func(ctx context.Context) (string, error)
	// Probe is the version of the module binary at path.
	Probe func(ctx context.Context, path string) (string, error)
	// Installer downloads modules; nil when this build trusts no release
	// key, so it can't install.
	Installer *Installer
	// CoreManaged is how to update a core a package manager owns (brew,
	// deb, rpm), "" when sax updates itself (the Mac pkg does).
	CoreManaged string
	// Reexec runs the (just updated) core again with args; it returns only
	// on failure.
	Reexec func(args []string) error
	// UpdatedFrom is the version a re-executed core was updated from (see
	// UpdatedEnv): it must not update itself again.
	UpdatedFrom string
}

const pluginUsage = `usage: sax plugin [list|ls]          modules: installed and latest versions
       sax plugin -i|i|install NAME...  install modules, or update them
       sax plugin -i                    update sax and every installed module

modules: term (sessions, sax mcp, nx, cuc, net, cmm), cm (sax cm, short:
sxcm), vm (the saxvm runtime, short: sxvm), k (clusters: sax k, short: sxk)`

// Plugin is `sax plugin` (sxp). It returns the exit code.
func Plugin(ctx context.Context, args []string, env Env, out, errOut io.Writer) int {
	if len(args) == 0 {
		return list(ctx, env, out)
	}
	switch args[0] {
	case "list", "ls":
		return list(ctx, env, out)
	case "-i", "i", "--install", "install":
		names := args[1:]
		for _, n := range names {
			if !Known(n) {
				fmt.Fprintf(errOut, "%s: no module %q (modules: %s)\n", env.says("sax plugin"), n, moduleNames())
				return 2
			}
		}
		if err := install(ctx, names, env, out); err != nil {
			fmt.Fprintln(errOut, env.says("sax plugin: "+err.Error()))
			return 1
		}
		return 0
	case "-h", "--help", "help":
		fmt.Fprintln(out, Usage(pluginUsage, PluginCommand, env.getenv()))
		return 0
	}
	fmt.Fprintf(errOut, "%s: unknown command %q\n%s\n", env.says("sax plugin"), args[0], Usage(pluginUsage, PluginCommand, env.getenv()))
	return 2
}

func moduleNames() string {
	names := make([]string, 0, len(All))
	for _, m := range All {
		names = append(names, m.Name)
	}
	return strings.Join(names, ", ")
}

// list prints each module's installed version next to the latest release.
// The release check runs while the modules are probed.
func list(ctx context.Context, env Env, out io.Writer) int {
	latestCh := make(chan string, 1)
	go func() {
		v := ""
		if env.Latest != nil {
			lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if got, err := env.Latest(lctx); err == nil {
				v = got
			}
			cancel()
		}
		latestCh <- v
	}()
	type row struct{ name, installed, where string }
	rows := []row{{name: "core", installed: env.Version}}
	for _, m := range All {
		installed, where := installedVersion(ctx, m.Name, env)
		rows = append(rows, row{m.Name, installed, where})
	}
	latest := <-latestCh

	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MODULE\tINSTALLED\tLATEST\tSTATUS")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.name, orDash(r.installed)+r.where, orDash(latest),
			status(r.name, r.installed, env.Version, latest))
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	if latest == "" {
		fmt.Fprintln(out, "(latest release unknown: offline?)")
	}
	return 0
}

// installedVersion is module name's version, and a note on where it is:
// built in, or why its binary gave no version. "" when not installed.
func installedVersion(ctx context.Context, name string, env Env) (string, string) {
	if env.Builtin[name] {
		return env.Version, " (built in)"
	}
	path, ok := Find(name, env.Version, env.Exe, env.Getenv)
	if !ok || env.Probe == nil {
		return "", ""
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	v, err := env.Probe(pctx, path)
	if err != nil {
		return "?", " (" + path + ": " + err.Error() + ")"
	}
	return v, ""
}

// status compares module name, installed at version installed, with the
// core and the latest release.
func status(name, installed, core, latest string) string {
	switch {
	case installed == "":
		return "not installed: sxp -i " + name
	case installed != core:
		return "doesn't match sax " + core + ": sxp -i " + name
	case latest != "" && updater.IsNewer(core, latest):
		return "update available"
	case latest != "":
		return "up to date"
	}
	return ""
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ProbeBinary runs `path --module-version` and returns its first line.
func ProbeBinary(ctx context.Context, path string) (string, error) {
	b, err := exec.CommandContext(ctx, path, VersionFlag).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("exit %d", exit.ExitCode())
		}
		return "", err
	}
	v, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	if v == "" {
		return "", errors.New("no version")
	}
	return v, nil
}

// getenv is env.Getenv, or no variables at all.
func (env Env) getenv() func(string) string {
	if env.Getenv != nil {
		return env.Getenv
	}
	return func(string) string { return "" }
}

// says rewrites "sax plugin" in s the way the user typed it (sxp).
func (env Env) says(s string) string { return Says(s, PluginCommand, env.getenv()) }
