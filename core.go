package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/term"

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
	// the module says its commands the way the user typed them (sxcm ...);
	// a module binary keeps what the core that ran it set
	if !modules.IsModuleBinary(os.Args[0]) {
		os.Setenv(modules.ProgEnv, modules.InvokedAs(os.Args[0], os.Args[1:]))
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
		if code, done := coreHelp(args[0]); done {
			os.Exit(code)
		}
	}
	runModule(modules.For(args), args)
}

// coreHelp answers what needs no module: help when term (which has the
// full help) isn't installed, and a word that isn't a command, with the
// closest one. Flags go on to term.
func coreHelp(word string) (code int, done bool) {
	exe, _ := os.Executable()
	installed := moduleInstalled(exe)
	switch {
	case word == "help" || word == "-h" || word == "--help":
		if installed("term") {
			return 0, false
		}
		modules.Help(os.Stdout, installed)
		return 0, true
	case strings.HasPrefix(word, "-") || modules.IsCommand(word):
		return 0, false
	}
	modules.Unknown(os.Stderr, word, installed)
	return 2, true
}

// moduleInstalled reports whether a module is built in or installed.
func moduleInstalled(exe string) func(string) bool {
	return func(name string) bool {
		if builtinModules[name] != nil {
			return true
		}
		_, ok := modules.Find(name, version, exe, os.Getenv)
		return ok
	}
}

// runModule runs module name with args: built in, else its binary in
// place of this process.
func runModule(name string, args []string) {
	exe, _ := os.Executable()
	if exe != "" {
		// modules record and relaunch this core, not their own versioned
		// file, which an update removes
		os.Setenv(modules.CoreEnv, exe)
	}
	if run := builtinModules[name]; run != nil {
		run(args)
		return
	}
	path, ok := modules.Find(name, version, exe, os.Getenv)
	if !ok {
		path, ok = offerModule(name, exe)
	}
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

// offerModule asks, on a terminal, to install missing module name, and
// returns its binary once installed.
func offerModule(name, exe string) (string, bool) {
	ctx := context.Background() // Ctrl-C at the prompt or during the download ends sax
	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
	installed, err := modules.Offer(ctx, name, pluginEnv(exe), interactive, os.Stdin, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sax: install the %s module: %v\n", name, err)
		return "", false
	}
	if !installed {
		return "", false
	}
	return modules.Find(name, version, exe, os.Getenv)
}

func doPlugin(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exe, _ := os.Executable()
	return modules.Plugin(ctx, args, pluginEnv(exe), os.Stdout, os.Stderr)
}

// pluginEnv is what sax plugin needs to know about this core.
func pluginEnv(exe string) modules.Env {
	builtin := make(map[string]bool, len(builtinModules))
	for name := range builtinModules {
		builtin[name] = true
	}
	env := modules.Env{
		Version:     version,
		Builtin:     builtin,
		Exe:         exe,
		Getenv:      os.Getenv,
		Latest:      latestRelease,
		Probe:       modules.ProbeBinary,
		CoreManaged: coreManaged(),
		Reexec: func(args []string) error {
			os.Setenv(modules.UpdatedEnv, version)
			return modules.Exec(exe, args)
		},
		UpdatedFrom: os.Getenv(modules.UpdatedEnv),
	}
	if keys := modules.TrustedKeys(); len(keys) > 0 {
		env.Installer = &modules.Installer{
			Home:     modules.Home(os.Getenv),
			Platform: modules.Platform(runtime.GOOS, runtime.GOARCH),
			Keys:     keys,
			Base:     modules.ReleaseBase,
		}
		if updater.PkgManaged() {
			env.Installer.InstallPkg = updater.PkgInstaller{Exe: pkgExe()}.Install
		}
	}
	return env
}

// pkgExe is the sax the Mac pkg installed, whose signature a new pkg must
// match.
func pkgExe() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		return real
	}
	return exe
}

// coreManaged is the command that updates a core a package manager owns,
// "" when sax updates itself.
func coreManaged() string {
	return updater.ManagedHint()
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

// saxExe is the sax to record in a unit file or command line, or to
// relaunch: the core that started this module ($SAX_CORE), else this
// binary.
func saxExe() (string, error) {
	if core := os.Getenv(modules.CoreEnv); core != "" {
		if st, err := os.Stat(core); err == nil && !st.IsDir() {
			return core, nil
		}
	}
	return os.Executable()
}
