package modules

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/asc/sax/internal/updater"
)

// install is sxp -i: modules move in lockstep with the core, so it brings
// the core to the latest release first (itself, or by telling which
// package manager command does), then installs names, and every module
// installed for an older version, at the core's version. No names:
// update what's installed.
func install(ctx context.Context, names []string, env Env, out io.Writer) error {
	in, err := installerFor(env)
	if err != nil {
		return err
	}
	in.Progress = out
	carry := union(names, Previous(in.Home))
	if len(carry) == 0 {
		return fmt.Errorf("no modules installed: name one to install (%s)", moduleNames())
	}
	latest, err := in.FetchManifest(ctx, "latest")
	if err != nil {
		return err
	}
	target := latest
	switch {
	case updater.IsNewer(env.Version, latest.Version) && env.UpdatedFrom != "":
		return fmt.Errorf("sax was just updated from %s but is %s, still older than %s: the release's core is wrong", env.UpdatedFrom, env.Version, latest.Version)
	case updater.IsNewer(env.Version, latest.Version) && env.CoreManaged == "":
		if env.Exe == "" || env.Reexec == nil {
			return errors.New("can't find this sax to update it")
		}
		err := in.UpdateCore(ctx, latest, env.Exe)
		if err == nil {
			fmt.Fprintf(out, "updated sax %s -> %s\n", env.Version, latest.Version)
			// the new core installs the modules at its version, with
			// those this one had built in: the new one may not
			return env.Reexec(append([]string{PluginCommand, "-i"}, union(carry, builtinNames(env))...))
		}
		if in.InstallPkg == nil {
			return err
		}
		// the Mac pkg needs a terminal and the password: without them the
		// modules still install, at this core's version
		fmt.Fprintf(out, "sax %s is out, but the Mac package didn't update: %v\ninstalling for %s now\n",
			latest.Version, err, env.Version)
		if target, err = in.FetchManifest(ctx, env.Version); err != nil {
			return err
		}
	case updater.IsNewer(env.Version, latest.Version):
		fmt.Fprintf(out, "sax %s is out: update sax with %s, then run sxp -i again; installing for %s now\n",
			latest.Version, env.CoreManaged, env.Version)
		fallthrough
	case latest.Version != env.Version:
		if target, err = in.FetchManifest(ctx, env.Version); err != nil {
			return err
		}
	}
	unlock, err := lockModules(in.Home)
	if err != nil {
		return err
	}
	defer unlock()
	for _, n := range carry {
		if err := in.Install(ctx, target, n); err != nil {
			return err
		}
	}
	Prune(in.Home, target.Version)
	return nil
}

// installerFor is env's installer, if this core can install at all.
func installerFor(env Env) (Installer, error) {
	if env.Installer == nil || len(env.Installer.Keys) == 0 {
		return Installer{}, errors.New("this build of sax has no release key, so it can't install modules: use a release of sax")
	}
	if !ValidVersion(env.Version) {
		return Installer{}, errors.New("a dev build can't install release modules: build them (go build -tags sax_cm -o sax-cm .) and point SAX_MODULES at them")
	}
	return *env.Installer, nil
}

// union is a, then what b adds, in All's order for b.
func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range append(append([]string(nil), a...), b...) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// Offer asks, on an interactive terminal, whether to install the missing
// module name, and installs it on yes. It reports whether the module is
// now installed. Without a terminal it asks nothing and returns false.
func Offer(ctx context.Context, name string, env Env, interactive bool, in io.Reader, out io.Writer) (bool, error) {
	if !interactive || env.Installer == nil || len(env.Installer.Keys) == 0 {
		return false, nil
	}
	inst, err := installerFor(env)
	if err != nil {
		return false, err
	}
	m, err := inst.FetchManifest(ctx, env.Version)
	if err != nil {
		return false, err
	}
	a, ok := m.Lookup(name, inst.Platform)
	if !ok {
		return false, fmt.Errorf("sax %s has no %s module for %s", m.Version, name, inst.Platform)
	}
	fmt.Fprintf(out, "The %s module isn't installed (%s). Install it now? [Y/n] ", name, humanSize(a.Size))
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil { // Ctrl-D, or no answer at all: don't install
		fmt.Fprintln(out)
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "", "y", "yes":
	default:
		return false, nil
	}
	inst.Progress = out
	unlock, err := lockModules(inst.Home)
	if err != nil {
		return false, err
	}
	defer unlock()
	if err := inst.Install(ctx, m, name); err != nil {
		return false, err
	}
	return true, nil
}

// Update is sax update: the core to the latest release, verified against
// the signed manifest, then the installed modules with it. It reports
// whether there was anything to update.
func Update(ctx context.Context, env Env, out io.Writer) (bool, error) {
	in, err := installerFor(env)
	if err != nil {
		return false, err
	}
	in.Progress = out
	latest, err := in.FetchManifest(ctx, "latest")
	if err != nil {
		return false, err
	}
	if !updater.IsNewer(env.Version, latest.Version) {
		return false, nil
	}
	if env.CoreManaged != "" {
		return false, fmt.Errorf("sax %s is out: this sax is managed by a package manager, update it with %s", latest.Version, env.CoreManaged)
	}
	if env.Exe == "" {
		return false, errors.New("can't find this sax to update it")
	}
	if err := in.UpdateCore(ctx, latest, env.Exe); err != nil {
		return false, err
	}
	fmt.Fprintf(out, "updated sax %s -> %s\n", env.Version, latest.Version)
	if mods := union(Previous(in.Home), builtinNames(env)); len(mods) > 0 && env.Reexec != nil {
		return true, env.Reexec(append([]string{PluginCommand, "-i"}, mods...))
	}
	return true, nil
}

// builtinNames are the modules compiled into this core, which a core-only
// update must install to keep.
func builtinNames(env Env) []string {
	var names []string
	for _, m := range All {
		if env.Builtin[m.Name] {
			names = append(names, m.Name)
		}
	}
	return names
}
