//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/sandbox"
)

const cmSandboxUsage = `usage: sax cm sandbox run [--machine M] [--name N] [--allow RULE]... [--allow-preset P,...] [--cred CRED]...
                          [--workspace DIR | --no-workspace] [--unsafe-workspace] [--vm] [--claude]
                          [-e K=V]... [-u USER] [-d | --rm] IMAGE [COMMAND [ARG...]]
       sax cm sandbox ls [--machine M]
       sax cm sandbox logs [--machine M] [-f] [--tail N] NAME
       sax cm sandbox policy [--machine M] [--add RULE]... [--remove RULE]... | [--set RULE,...] NAME
       sax cm sandbox rm [--machine M] NAME...

A sandbox is a container for an agent whose only way out is an egress
proxy that allows just the listed hosts (none by default). It runs on its
own internal network, walled off from the host; HTTP_PROXY and
HTTPS_PROXY point at the proxy, which the engine serves on the network's
gateway. It runs without raw sockets and with no-new-privileges. The
workspace (default: the current directory) is mounted at the same path
and is the working directory; /, your home directory and directories
holding the engine's sockets are refused unless --unsafe-workspace.

RULE: example.com, *.example.com (subdomains), 10.0.0.0/8 or an address,
each with an optional :port, or * for every public host, or @PRESET for a
tool's hosts (--allow-preset P is @P). Private and loopback addresses stay
blocked unless an address rule lists them. PRESET: alpine, anthropic, claude,
copilot, crates, debian, deno, github, gitlab, go, google, maven, npm,
nuget, openai, packagist, pypi, rubygems, ubuntu. Preset image is the
presets an agent image's label lists (sax cm image builds set it), read
when the sandbox starts.

--name defaults to sandbox-<workspace directory>. --vm runs the sandbox
in its own VM (--isolation vm, where the engine has saxvm).

logs prints the proxy's decisions (allow, credential, deny, error) the
engine keeps, -f follows new ones. policy prints the allow-list, or
changes it while the sandbox runs: new connections follow it at once.

CRED: HOST[:PORT]=env:NAME or HOST[:PORT]=file:PATH, then optionally
,header=NAME and ,scheme=WORD (default: Authorization: Bearer <secret>;
another header gets the secret alone). The secret is read here and given
to the engine, never to the sandbox: for HTTPS to HOST (port 443 unless
given) the proxy ends TLS with the sandbox's own CA, which the sandbox
trusts (SSL_CERT_FILE, NODE_EXTRA_CA_CERTS...), and adds the header on
its way out. HOST is allowed too. Other hosts stay end-to-end TLS.

--claude signs Claude Code in with your login the same way: the proxy
adds the token to api.anthropic.com, the sandbox gets a placeholder in
CLAUDE_CODE_OAUTH_TOKEN, Claude Code's hosts (preset claude), and a
~/.claude.json with onboarding done. See sax cm claude.`

// sandboxRun is a parsed sax cm sandbox run.
type sandboxRun struct {
	machine string
	opts    sandbox.Options
	claude  bool // use this machine's Claude login, through the proxy
}

// parseSandboxRun reads run's flags. cwd is the default workspace; env
// decides which workspaces are allowed.
func parseSandboxRun(args []string, cwd string, wsEnv workspaceEnv) (sandboxRun, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var r sandboxRun
	var allow, presets, env, creds multiFlag
	fs.StringVar(&r.machine, "machine", machine.DefaultName, "")
	fs.StringVar(&r.opts.Name, "name", "", "")
	fs.Var(&allow, "allow", "")
	fs.Var(&creds, "cred", "")
	fs.Var(&presets, "allow-preset", "")
	fs.BoolVar(&r.opts.VM, "vm", false, "")
	fs.BoolVar(&r.claude, "claude", false, "")
	ws := fs.String("workspace", cwd, "")
	noWS := fs.Bool("no-workspace", false, "")
	unsafe := fs.Bool("unsafe-workspace", false, "")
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
	if r.opts.Rm && r.opts.Detach {
		return r, errors.New("--rm and -d don't go together: remove a detached sandbox with sax cm sandbox rm")
	}
	r.opts.Image, r.opts.Cmd = fs.Arg(0), fs.Args()[1:]
	r.opts.Allow, r.opts.Env = append(allow, sandbox.PresetRules(presets)...), resolveEnv(env, os.LookupEnv)
	if _, err := sandbox.ExpandRules(r.opts.Allow); err != nil {
		return r, err
	}
	for _, spec := range creds {
		c, err := sandbox.ParseCred(spec, os.LookupEnv, os.ReadFile)
		if err != nil {
			return r, err
		}
		r.opts.Creds = append(r.opts.Creds, c)
	}
	if !*noWS {
		w, err := sandboxWorkspace(*ws, wsEnv, *unsafe)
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

// doCMSandbox is sax cm sandbox.
func doCMSandbox(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, helpText("cm", cmSandboxUsage))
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
	case "logs":
		err = cmSandboxLogs(ctx, args[1:], out)
	case "policy":
		err = cmSandboxPolicy(ctx, args[1:], out, errOut)
	case "help", "-h", "--help":
		fmt.Fprintln(out, helpText("cm", cmSandboxUsage))
		return 0
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	var usage usageError
	switch {
	case errors.As(err, &usage):
		fmt.Fprintf(errOut, "%s\n%s\n", says("cm", "sax cm sandbox: "+err.Error()), helpText("cm", cmSandboxUsage))
		return 2
	case err != nil:
		fmt.Fprintln(errOut, says("cm", "sax cm sandbox: "+err.Error()))
		return 1
	}
	return code
}

func cmSandboxRun(ctx context.Context, args []string, out, errOut io.Writer) (int, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	r, err := parseSandboxRun(args, cwd, currentWorkspaceEnv())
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
	if r.claude {
		if r.opts, err = withClaude(r.opts, claudeHost(), errOut); err != nil {
			return 0, err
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
