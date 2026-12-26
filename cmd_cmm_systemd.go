//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/machine"
)

// cmmSystemd prints (or with -o, writes) a systemd unit that brings the
// compose project up at boot, as Quadlet does for Podman: up -d on start,
// stop on stop. --user: a user unit, on the user's rootless engine.
// --backup adds a service and a timer that back up its volumes.
func cmmSystemd(ctx context.Context, g cmmGlobal, fs *flag.FlagSet, args []string, out io.Writer) error {
	user := fs.Bool("user", false, "")
	dir := fs.String("o", "", "")
	var bk backupSchedule
	bk.register(fs)
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	if err := bk.check(fs); err != nil {
		return err
	}
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return err
	}
	spec, err := systemdSpecFor(g, p, *user)
	if err != nil {
		return err
	}
	units := []unitFile{{name: "sax-cmm-" + p.Name + ".service", text: systemdUnit(spec)}}
	if bk.schedule != "" {
		more, err := backupUnits(spec, bk, p)
		if err != nil {
			return err
		}
		units = append(units, more...)
	}
	if *dir == "" {
		return printUnits(out, units)
	}
	return writeUnits(out, *dir, units, *user)
}

// systemdSpecFor is the unit's sax, project directory and flags, checked
// for what a unit file can't hold.
func systemdSpecFor(g cmmGlobal, p *types.Project, user bool) (systemdSpec, error) {
	exe, err := saxExe()
	if err != nil {
		return systemdSpec{}, fmt.Errorf("locate sax: %w", err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return systemdSpec{}, fmt.Errorf("locate sax: %w", err)
	}
	flags, err := cmmProjectFlags(g, p.Name, p.WorkingDir, p.ComposeFiles)
	if err != nil {
		return systemdSpec{}, err
	}
	if err := unitSafe(append([]string{exe, p.WorkingDir}, flags...)...); err != nil {
		return systemdSpec{}, err
	}
	return systemdSpec{Project: p.Name, WorkingDir: p.WorkingDir, Sax: exe, Flags: flags, User: user}, nil
}

// unitSafe refuses words with control characters, which a unit file
// can't hold.
func unitSafe(words ...string) error {
	for _, w := range words {
		if strings.ContainsFunc(w, unicode.IsControl) {
			return fmt.Errorf("%q has a control character, which a unit file can't hold", w)
		}
	}
	return nil
}

// unitFile is one generated unit.
type unitFile struct{ name, text string }

// printUnits prints one unit as is, several each under its name.
func printUnits(out io.Writer, units []unitFile) error {
	var b strings.Builder
	for i, u := range units {
		if len(units) > 1 {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "# ==> %s <==\n", u.name)
		}
		b.WriteString(u.text)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// writeUnits writes the units into dir and says how to enable them: the
// project's service, and the backup's timer rather than its service.
func writeUnits(out io.Writer, dir string, units []unitFile, user bool) error {
	var enable []string
	for _, u := range units {
		path := filepath.Join(dir, u.name)
		if err := os.WriteFile(path, []byte(u.text), 0o644); err != nil {
			return err
		}
		fmt.Fprintln(out, "wrote", path)
		if !strings.HasSuffix(u.name, backupServiceSuffix) {
			enable = append(enable, strings.TrimSuffix(u.name, ".service"))
		}
	}
	ctl := "sudo systemctl"
	if user {
		ctl = "systemctl --user"
	}
	fmt.Fprintf(out, "  %s daemon-reload && %s enable --now %s\n", ctl, ctl, strings.Join(enable, " "))
	if user {
		fmt.Fprintln(out, "  to start it at boot, before you log in: sudo loginctl enable-linger $USER")
	}
	return nil
}

// cmmProjectFlags are the sax cmm flags that load this project again from
// anywhere: absolute files, the project directory (its .env, relative
// paths), the project name, profiles, env files. The environment of the
// shell is not captured: put variables in an env file.
func cmmProjectFlags(g cmmGlobal, name, dir string, files []string) ([]string, error) {
	var flags []string
	for _, f := range files {
		flags = append(flags, "-f", f)
	}
	flags = append(flags, "--project-directory", dir, "-p", name)
	for _, p := range g.load.Profiles {
		flags = append(flags, "--profile", p)
	}
	for _, e := range g.load.EnvFiles {
		abs, err := filepath.Abs(e)
		if err != nil {
			return nil, err
		}
		flags = append(flags, "--env-file", abs)
	}
	if g.machine != machine.DefaultName {
		flags = append(flags, "--machine", g.machine)
	}
	return flags, nil
}

type systemdSpec struct {
	Project, WorkingDir, Sax string
	Flags                    []string // sax cmm's project flags
	User                     bool     // a user unit on the rootless engine
}

// engineUnit is the engine service the units need, and the target the
// project's unit is wanted by.
func (s systemdSpec) engineUnit() (engine, target string) {
	if s.User {
		return "sax-rootless.service", "default.target"
	}
	return "sax-engine.service", "multi-user.target"
}

// command is a sax cmm command line for the project, quoted for a unit.
func (s systemdSpec) command(sub ...string) string {
	words := append(append([]string{s.Sax, "cmm"}, s.Flags...), sub...)
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = systemdQuote(w)
	}
	return strings.Join(quoted, " ")
}

// serviceHead starts the [Service] section: a oneshot in the project
// directory and, for a user unit, the rootless engine's sockets.
func (s systemdSpec) serviceHead(b *strings.Builder) {
	fmt.Fprintf(b, "[Service]\nType=oneshot\nWorkingDirectory=%s\n",
		strings.ReplaceAll(s.WorkingDir, "%", "%%")) // a path setting: the rest of the line, unquoted
	if s.User {
		b.WriteString("Environment=SAX_ENGINE_SOCK=%t/sax/engine.sock\n")
		b.WriteString("Environment=SAX_BUILDKIT_SOCK=%t/sax/buildkit/buildkitd.sock\n")
	}
}

func systemdUnit(s systemdSpec) string {
	engine, target := s.engineUnit()
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by sax cmm systemd. Regenerate it when the project's files move.\n")
	fmt.Fprintf(&b, "[Unit]\nDescription=compose project %s on the sax engine\n", s.Project)
	// Wants, not Requires: with Requires systemd restarts this unit with
	// the engine, so an engine restart or upgrade would stop and start
	// every container. The engine keeps them running across its own
	// restarts; After still stops them before the engine at shutdown.
	fmt.Fprintf(&b, "Wants=%s network-online.target\nAfter=%s network-online.target\n\n", engine, engine)
	s.serviceHead(&b)
	b.WriteString("RemainAfterExit=yes\n")
	fmt.Fprintf(&b, "ExecStart=%s\n", s.command("up", "-d", "--remove-orphans"))
	fmt.Fprintf(&b, "ExecStop=%s\n", s.command("stop"))
	b.WriteString("# pulling and building can take a while\nTimeoutStartSec=0\n")
	// an up that finds the engine not serving yet (a boot race, or the
	// rootless engine, which can't tell systemd when it's ready) is retried
	b.WriteString("Restart=on-failure\nRestartSec=10s\n\n")
	fmt.Fprintf(&b, "[Install]\nWantedBy=%s\n", target)
	return b.String()
}

// systemdQuote makes w one word of a unit's command line: % and $ are
// doubled (no specifiers, no variables), and a word with spaces or quotes
// is double-quoted.
func systemdQuote(w string) string {
	w = strings.NewReplacer("%", "%%", "$", "$$").Replace(w)
	if w != "" && !strings.ContainsAny(w, " \t\"'\\;") {
		return w
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w) + `"`
}
