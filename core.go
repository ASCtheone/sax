package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/asc/sax/internal/modules"
	"github.com/asc/sax/internal/updater"
)

// Set via ldflags at build time.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

// builtinModules are the modules compiled into this binary, by name; each
// runs the whole sax command line (args without the program name). The
// default build has them all; -tags sax_core has none, and sax_term,
// sax_cm and sax_vm build one module's binary.
var builtinModules = map[string]func(args []string){}

// main is the core: version, self-update and sax plugin, then the module
// that owns the command, built in or its sax-<module> binary.
func main() {
	// the version flags answer under every name (sxcm --version too)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version", "-v":
			fmt.Printf("sax %s (commit %s, built %s)\n", version, commit, date)
			return
		case modules.VersionFlag:
			fmt.Println(version)
			return
		}
	}
	args := modules.Alias(os.Args[0], os.Args[1:])
	if len(args) > 0 {
		switch args[0] {
		case "update":
			doSelfUpdate(len(args) > 1 && args[1] == "--force")
			return
		case modules.PluginCommand:
			os.Exit(doPlugin(args[1:]))
		}
	}
	runModule(modules.For(args), args)
}

// runModule runs module name with args: built in, else its binary in
// place of this process.
func runModule(name string, args []string) {
	if run := builtinModules[name]; run != nil {
		run(args)
		return
	}
	exe, _ := os.Executable()
	path, ok := modules.Find(name, version, exe, os.Getenv)
	if !ok {
		fmt.Fprintf(os.Stderr, "sax: the %s module isn't installed: run sxp -i %s (or sax plugin -i %s)\n", name, name, name)
		os.Exit(1)
	}
	if modules.IsSelf(path, exe, name) {
		fmt.Fprintf(os.Stderr, "sax: %s isn't the %s module: it is this sax (%s) without it\n", path, name, exe)
		os.Exit(1)
	}
	if err := modules.Exec(path, args); err != nil {
		fmt.Fprintf(os.Stderr, "sax: run the %s module (%s): %v\n", name, path, err)
		os.Exit(1)
	}
}

func doPlugin(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exe, _ := os.Executable()
	builtin := make(map[string]bool, len(builtinModules))
	for name := range builtinModules {
		builtin[name] = true
	}
	return modules.Plugin(ctx, args, modules.Env{
		Version: version,
		Builtin: builtin,
		Exe:     exe,
		Getenv:  os.Getenv,
		Latest:  latestRelease,
		Probe:   modules.ProbeBinary,
	}, os.Stdout, os.Stderr)
}

// latestRelease is the newest sax release's version.
func latestRelease(ctx context.Context) (string, error) {
	type result struct {
		v   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, _, err := updater.CheckForUpdate(version)
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		if r.v != "" {
			return r.v, nil
		}
		return "", r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
