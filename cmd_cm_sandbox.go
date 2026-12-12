package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/sandbox"
)

const cmSandboxUsage = `usage: sax cm sandbox run [--machine M] [--name N] [--allow RULE]... [--workspace DIR | --no-workspace]
                          [-e K=V]... [-u USER] [-d] [--rm] IMAGE [COMMAND [ARG...]]
       sax cm sandbox ls [--machine M]
       sax cm sandbox rm [--machine M] NAME...

A sandbox is a container for an agent whose only way out is an egress
proxy that allows just the listed hosts (none by default). It runs on its
own internal network; HTTP_PROXY and HTTPS_PROXY point at the proxy, which
the engine serves on the network's gateway. The workspace (default: the
current directory) is mounted at the same path and is the working
directory.

RULE: example.com, *.example.com (subdomains), 10.0.0.0/8 or an address,
each with an optional :port, or * for every public host. Private and
loopback addresses stay blocked unless an address rule lists them.
--name defaults to sandbox-<workspace directory>.`

// sandboxRun is a parsed sax cm sandbox run.
type sandboxRun struct {
	machine string
	opts    sandbox.Options
}

// parseSandboxRun reads run's flags. cwd is the default workspace; home is
// what the machine shares (empty: everything, as on Linux).
func parseSandboxRun(args []string, cwd, home string) (sandboxRun, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var r sandboxRun
	var allow, env multiFlag
	fs.StringVar(&r.machine, "machine", machine.DefaultName, "")
	fs.StringVar(&r.opts.Name, "name", "", "")
	fs.Var(&allow, "allow", "")
	ws := fs.String("workspace", cwd, "")
	noWS := fs.Bool("no-workspace", false, "")
	fs.Var(&env, "e", "")
	fs.Var(&env, "env", "")
	fs.StringVar(&r.opts.User, "u", "", "")
	fs.StringVar(&r.opts.User, "user", "", "")
	fs.BoolVar(&r.opts.Detach, "d", false, "")
	fs.BoolVar(&r.opts.Detach, "detach", false, "")
	fs.BoolVar(&r.opts.Rm, "rm", false, "")
	if err := fs.Parse(args); err != nil {
		return r, err
	}
	if fs.NArg() < 1 {
		return r, errors.New("run needs an image")
	}
	r.opts.Image, r.opts.Cmd = fs.Arg(0), fs.Args()[1:]
	r.opts.Allow, r.opts.Env = allow, resolveEnv(env, os.LookupEnv)
	if !*noWS {
		w, err := sandboxWorkspace(*ws, home)
		if err != nil {
			return r, err
		}
		r.opts.Workspace = w
	}
	if r.opts.Name == "" {
		r.opts.Name = sandbox.DefaultName(cwd)
		if r.opts.Workspace != "" {
			r.opts.Name = sandbox.DefaultName(r.opts.Workspace)
		}
	}
	return r, sandbox.ValidName(r.opts.Name)
}

// sandboxWorkspace makes dir absolute and checks that the machine can
// mount it: a machine VM shares only home.
func sandboxWorkspace(dir, home string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("workspace %s: %w", dir, err)
	}
	if home == "" {
		return abs, nil
	}
	if rel, err := filepath.Rel(home, abs); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("workspace %s is outside %s, the only directory the machine shares (use --workspace or --no-workspace)", abs, home)
	}
	return abs, nil
}

// doCMSandbox is sax cm sandbox.
func doCMSandbox(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, cmSandboxUsage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	code := 0
	switch args[0] {
	case "run":
		code, err = cmSandboxRun(ctx, args[1:], out, errOut)
	case "ls", "list":
		err = cmSandboxList(ctx, args[1:], out)
	case "rm", "remove":
		err = cmSandboxRemove(ctx, args[1:], out)
	case "help", "-h", "--help":
		fmt.Fprintln(out, cmSandboxUsage)
		return 0
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	var usage usageError
	switch {
	case errors.As(err, &usage):
		fmt.Fprintf(errOut, "sax cm sandbox: %v\n%s\n", err, cmSandboxUsage)
		return 2
	case err != nil:
		fmt.Fprintln(errOut, "sax cm sandbox:", err)
		return 1
	}
	return code
}

func cmSandboxRun(ctx context.Context, args []string, out, errOut io.Writer) (int, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	home := ""
	if !machine.NativeOnly() {
		home, _ = os.UserHomeDir()
	}
	r, err := parseSandboxRun(args, cwd, home)
	if err != nil {
		return 0, usageError{err}
	}
	if fd := int(os.Stdin.Fd()); !r.opts.Detach && term.IsTerminal(fd) && term.IsTerminal(int(os.Stdout.Fd())) {
		r.opts.TTY = true
		if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			r.opts.Width, r.opts.Height = uint(w), uint(h)
		}
		r.opts.BeforeAttach = func() (func(), error) {
			old, err := term.MakeRaw(fd)
			if err != nil {
				return nil, fmt.Errorf("raw terminal: %w", err)
			}
			return func() { _ = term.Restore(fd, old) }, nil
		}
	}
	c, err := cmmConnect(r.machine)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return sandbox.Run(ctx, c, r.opts, os.Stdin, out, errOut)
}

// parseMachineFlag reads --machine and returns the other arguments.
func parseMachineFlag(cmd string, args []string) (string, []string, error) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("machine", machine.DefaultName, "")
	if err := fs.Parse(args); err != nil {
		return "", nil, usageError{err}
	}
	return *name, fs.Args(), nil
}

func cmSandboxList(ctx context.Context, args []string, out io.Writer) error {
	name, rest, err := parseMachineFlag("ls", args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageError{fmt.Errorf("unexpected argument %q", rest[0])}
	}
	c, err := cmmConnect(name)
	if err != nil {
		return err
	}
	defer c.Close()
	list, err := sandbox.List(ctx, c)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tIMAGE\tSTATUS\tWORKSPACE")
	for _, s := range list {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, s.Image, s.State, s.Workspace)
	}
	return tw.Flush()
}

func cmSandboxRemove(ctx context.Context, args []string, out io.Writer) error {
	name, rest, err := parseMachineFlag("rm", args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageError{errors.New("rm needs a sandbox name")}
	}
	c, err := cmmConnect(name)
	if err != nil {
		return err
	}
	defer c.Close()
	for _, s := range rest {
		if err := sandbox.Remove(ctx, c, s); err != nil {
			return err
		}
		fmt.Fprintln(out, s)
	}
	return nil
}
