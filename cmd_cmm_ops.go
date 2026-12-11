package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"

	"golang.org/x/term"

	"github.com/asc/sax/internal/cmm"
)

// exitCodeError carries an exec's exit code out to the process.
type exitCodeError struct{ code int }

func (e exitCodeError) Error() string { return "exit status " + strconv.Itoa(e.code) }

// cmmOps are the commands that work on a running project.
func cmmOps(ctx context.Context, g cmmGlobal, cmd string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch cmd {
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
