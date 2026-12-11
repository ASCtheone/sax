package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/machine"
)

// exitCodeError carries an exec's exit code out to the process.
type exitCodeError struct{ code int }

func (e exitCodeError) Error() string { return "exit status " + strconv.Itoa(e.code) }

// cmmOps are the commands that work on a running project.
func cmmOps(ctx context.Context, g cmmGlobal, cmd string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch cmd {
	case "view":
		return cmmViewCommand(ctx, g, args, out)
	case "net":
		return cmmNetCommand(ctx, g, args, out)
	case "_tab":
		return cmmTabCommand(ctx, g, args, out)
	case "logs":
		var o cmm.LogsOptions
		fs.BoolVar(&o.Follow, "f", false, "")
		fs.BoolVar(&o.Follow, "follow", false, "")
		fs.BoolVar(&o.Timestamps, "t", false, "")
		fs.BoolVar(&o.Timestamps, "timestamps", false, "")
		fs.BoolVar(&o.NoPrefix, "no-log-prefix", false, "")
		fs.StringVar(&o.Tail, "n", "all", "")
		fs.StringVar(&o.Tail, "tail", "all", "")
		services, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		o.Services = services
		return withRunner(ctx, g, out, func(r *cmm.Runner) error { return r.Logs(ctx, out, o) })
	case "restart", "stop", "start", "pull":
		services, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		return withRunner(ctx, g, out, func(r *cmm.Runner) error {
			switch cmd {
			case "restart":
				return r.Restart(ctx, services)
			case "stop":
				return r.Stop(ctx, services)
			case "start":
				return r.Start(ctx, services)
			}
			return r.Pull(ctx, services)
		})
	case "exec":
		return cmmExec(ctx, g, args, out)
	case "run":
		return cmmRun(ctx, g, args, out)
	case "build":
		var o cmm.BuildOptions
		fs.BoolVar(&o.NoCache, "no-cache", false, "")
		fs.BoolVar(&o.Pull, "pull", false, "")
		fs.BoolVar(&o.Quiet, "q", false, "")
		fs.BoolVar(&o.Quiet, "quiet", false, "")
		services, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		o.Services = services
		return withRunner(ctx, g, out, func(r *cmm.Runner) error { return r.Build(ctx, o) })
	}
	return usageError{fmt.Errorf("unknown command %q", cmd)}
}

func withRunner(ctx context.Context, g cmmGlobal, out io.Writer, fn func(*cmm.Runner) error) error {
	r, err := cmmRunner(ctx, g, out)
	if err != nil {
		return err
	}
	return fn(r)
}

// parseExec reads docker compose exec's flags: SERVICE COMMAND [ARGS...].
func parseExec(args []string, stdinTTY bool) (cmm.ExecOptions, error) {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o cmm.ExecOptions
	var env multiFlag
	noTTY := fs.Bool("T", false, "")
	fs.BoolVar(noTTY, "no-tty", false, "")
	fs.BoolVar(&o.Detach, "d", false, "")
	fs.BoolVar(&o.Detach, "detach", false, "")
	fs.StringVar(&o.User, "u", "", "")
	fs.StringVar(&o.User, "user", "", "")
	fs.StringVar(&o.WorkingDir, "w", "", "")
	fs.StringVar(&o.WorkingDir, "workdir", "", "")
	fs.Var(&env, "e", "")
	fs.Var(&env, "env", "")
	fs.IntVar(&o.Index, "index", 0, "")
	fs.BoolVar(&o.Privileged, "privileged", false, "")
	if err := fs.Parse(args); err != nil {
		return o, usageError{err}
	}
	if fs.NArg() < 2 {
		return o, usageError{fmt.Errorf("exec needs a service and a command")}
	}
	o.Service, o.Cmd, o.Env = fs.Arg(0), fs.Args()[1:], env
	// like compose: a TTY and stdin by default when stdin is a terminal
	o.TTY = !*noTTY && stdinTTY
	o.Interactive = !o.Detach
	return o, nil
}

func cmmExec(ctx context.Context, g cmmGlobal, args []string, out io.Writer) error {
	fd := int(os.Stdin.Fd())
	o, err := parseExec(args, term.IsTerminal(fd))
	if err != nil {
		return err
	}
	if o.TTY {
		if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			o.Width, o.Height = uint(w), uint(h)
		}
		old, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("raw terminal: %w", err)
		}
		defer func() { _ = term.Restore(fd, old) }()
	}
	r, err := cmmRunner(ctx, g, out)
	if err != nil {
		return err
	}
	code, err := r.Exec(ctx, o, os.Stdin, out, os.Stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return exitCodeError{code}
	}
	return nil
}

// upAttached is up without -d: start, then follow the logs until every
// container ends or Ctrl-C, which stops the project as compose does.
func upAttached(ctx context.Context, r *cmm.Runner, o cmm.UpOptions, services []string, out io.Writer) error {
	if err := r.Up(ctx, o); err != nil {
		return err
	}
	err := r.Logs(ctx, out, cmm.LogsOptions{Follow: true, Tail: "all", Services: services})
	if ctx.Err() == nil {
		return err
	}
	fmt.Fprintln(out, "Gracefully stopping...")
	return r.Stop(context.WithoutCancel(ctx), services)
}

// cmmBuilder builds with the sax-build helper on the machine's BuildKit,
// as sax cm build does; the image lands in the engine's store.
func cmmBuilder(machineName string) cmm.Builder {
	return func(ctx context.Context, argv []string) error {
		m, err := machine.NewManager()
		if err != nil {
			return err
		}
		addr, err := buildkitAddr(m, machineName)
		if err != nil {
			return err
		}
		exe, _ := os.Executable()
		helper, err := machine.FindBuildHelper(os.Getenv, exe)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, helper, append([]string{"--addr", addr}, argv...)...)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		return cmd.Run()
	}
}

// parseRun reads docker compose run's flags: SERVICE [COMMAND [ARGS...]].
func parseRun(args []string, stdinTTY bool) (cmm.RunOptions, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o cmm.RunOptions
	var env multiFlag
	noTTY := fs.Bool("T", false, "")
	fs.BoolVar(noTTY, "no-TTY", false, "")
	entrypoint := fs.String("entrypoint", "\x00", "")
	fs.BoolVar(&o.Detach, "d", false, "")
	fs.BoolVar(&o.Detach, "detach", false, "")
	fs.BoolVar(&o.Rm, "rm", false, "")
	fs.BoolVar(&o.NoDeps, "no-deps", false, "")
	fs.BoolVar(&o.ServicePorts, "service-ports", false, "")
	fs.StringVar(&o.Name, "name", "", "")
	fs.StringVar(&o.User, "u", "", "")
	fs.StringVar(&o.User, "user", "", "")
	fs.StringVar(&o.WorkingDir, "w", "", "")
	fs.StringVar(&o.WorkingDir, "workdir", "", "")
	fs.Var(&env, "e", "")
	fs.Var(&env, "env", "")
	if err := fs.Parse(args); err != nil {
		return o, usageError{err}
	}
	if fs.NArg() < 1 {
		return o, usageError{fmt.Errorf("run needs a service")}
	}
	o.Service, o.Cmd, o.Env = fs.Arg(0), fs.Args()[1:], env
	if *entrypoint != "\x00" {
		o.Entrypoint = []string{}
		if *entrypoint != "" {
			o.Entrypoint = []string{*entrypoint}
		}
	}
	o.TTY = !*noTTY && stdinTTY && !o.Detach
	o.Interactive = !o.Detach
	return o, nil
}

func cmmRun(ctx context.Context, g cmmGlobal, args []string, out io.Writer) error {
	fd := int(os.Stdin.Fd())
	o, err := parseRun(args, term.IsTerminal(fd) && term.IsTerminal(int(os.Stdout.Fd())))
	if err != nil {
		return err
	}
	o.Env = resolveEnv(o.Env, os.LookupEnv)
	r, err := cmmRunner(ctx, g, out)
	if err != nil {
		return err
	}
	if o.TTY {
		if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			o.Width, o.Height = uint(w), uint(h)
		}
		o.BeforeAttach = func() (func(), error) {
			old, err := term.MakeRaw(fd)
			if err != nil {
				return nil, fmt.Errorf("raw terminal: %w", err)
			}
			return func() { _ = term.Restore(fd, old) }, nil
		}
	}
	code, err := r.Run(ctx, o, os.Stdin, out, os.Stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return exitCodeError{code}
	}
	return nil
}

// resolveEnv takes a bare -e KEY from the host environment, and drops it
// when the host has none, as docker compose does.
func resolveEnv(env []string, lookup func(string) (string, bool)) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.Contains(kv, "=") {
			out = append(out, kv)
		} else if v, ok := lookup(kv); ok {
			out = append(out, kv+"="+v)
		}
	}
	return out
}
