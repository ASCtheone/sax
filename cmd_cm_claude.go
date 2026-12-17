//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"golang.org/x/term"

	"github.com/asc/sax/internal/claudelogin"
	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/sandbox"
)

const cmClaudeUsage = `usage: sax cm claude status
       sax cm claude login           save a token from claude setup-token (read from stdin)
       sax cm claude logout          delete the saved token
       sax cm claude network [--machine M] [--allow RULE]... [--allow-preset P,...] NAME

Claude Code in a sandbox or container uses your Claude login without
ever holding it: the engine's egress proxy adds the token to requests to
api.anthropic.com, and Claude Code inside only gets a placeholder in
CLAUDE_CODE_OAUTH_TOKEN. A prompt-injected agent has no token to leak.

The login is, in order: $CLAUDE_CODE_OAUTH_TOKEN; the token sax cm
claude login saved (the macOS Keychain, else ~/.sax/claude-token);
Claude Code's own login on this machine. Claude Code's login is an
access token that lasts hours (Claude Code here refreshes it, sax
doesn't), so for long runs make a year-long one with claude setup-token
and save it with sax cm claude login. status says which is used.

  sax cm sandbox run --claude [--vm] IMAGE claude
      a sandbox: Claude's hosts and the workspace, nothing else

  docker run $(sax cm claude network NAME) -it IMAGE claude
      any container: network makes a network whose proxy adds the
      login, allowing every public host (or --allow), and prints the
      docker run flags that join it: the network, the proxy, the
      proxy's CA, and the placeholder. Claude Code asks for a theme on
      its first start there (a sandbox gets it set). sax cm sandbox logs NAME shows
      its traffic; sax cm sandbox rm NAME deletes it. The engine keeps
      the login in memory: after it restarts, make the network again.`

// claudeHost is where logins are found; tests replace it.
var claudeHost = claudelogin.DefaultHost

// withClaude returns o signed in with host's Claude login, and says
// which login it is.
func withClaude(o sandbox.Options, host claudelogin.Host, errOut io.Writer) (sandbox.Options, error) {
	l, err := claudelogin.Find(host)
	if err != nil {
		return o, err
	}
	fmt.Fprintln(errOut, l.Describe(host.Now()))
	return claudelogin.Setup(l).Apply(o)
}

// doCMClaude is sax cm claude.
func doCMClaude(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, helpText("cm", cmClaudeUsage))
		return 2
	}
	var err error
	switch args[0] {
	case "status":
		err = cmClaudeStatus(args[1:], out)
	case "login":
		err = cmClaudeLogin(args[1:], in, out, errOut)
	case "logout":
		err = cmClaudeLogout(args[1:], out)
	case "network", "net":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		err = cmClaudeNetwork(ctx, args[1:], out, errOut)
	case "help", "-h", "--help":
		fmt.Fprintln(out, helpText("cm", cmClaudeUsage))
		return 0
	default:
		err = usageError{fmt.Errorf("unknown command %q", args[0])}
	}
	var usage usageError
	switch {
	case errors.As(err, &usage):
		fmt.Fprintf(errOut, "%s\n%s\n", says("cm", "sax cm claude: "+err.Error()), helpText("cm", cmClaudeUsage))
		return 2
	case err != nil:
		fmt.Fprintln(errOut, says("cm", "sax cm claude: "+err.Error()))
		return 1
	}
	return 0
}

func noArgs(cmd string, args []string) error {
	if len(args) > 0 {
		return usageError{fmt.Errorf("%s takes no arguments", cmd)}
	}
	return nil
}

func cmClaudeStatus(args []string, out io.Writer) error {
	if err := noArgs("status", args); err != nil {
		return err
	}
	h := claudeHost()
	l, err := claudelogin.Find(h)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, l.Describe(h.Now()))
	return nil
}

// cmClaudeLogin reads a token from in (without echo on a terminal) and
// saves it.
func cmClaudeLogin(args []string, in io.Reader, out, errOut io.Writer) error {
	if err := noArgs("login", args); err != nil {
		return err
	}
	token, err := readToken(in, errOut)
	if err != nil {
		return err
	}
	if err := claudelogin.Save(claudeHost(), token); err != nil {
		return err
	}
	fmt.Fprintln(out, "saved: sandboxes with --claude and sax cm claude network use it")
	return nil
}

// readToken reads one line; from a terminal it asks without echo.
func readToken(in io.Reader, errOut io.Writer) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(errOut, "token from claude setup-token (not shown): ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(errOut)
		return string(b), err
	}
	line, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// forgetClaude deletes the saved token; tests replace it.
var forgetClaude = claudelogin.Forget

func cmClaudeLogout(args []string, out io.Writer) error {
	if err := noArgs("logout", args); err != nil {
		return err
	}
	if err := forgetClaude(); err != nil {
		return err
	}
	fmt.Fprintln(out, "the saved token is deleted")
	return nil
}

// claudeNetwork is a parsed sax cm claude network.
type claudeNetwork struct {
	machine, name string
	allow         []string
}

func parseClaudeNetwork(args []string) (claudeNetwork, error) {
	fs := flag.NewFlagSet("network", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var n claudeNetwork
	var allow, presets multiFlag
	fs.StringVar(&n.machine, "machine", machine.DefaultName, "")
	fs.Var(&allow, "allow", "")
	fs.Var(&presets, "allow-preset", "")
	if err := fs.Parse(args); err != nil {
		return n, err
	}
	if fs.NArg() != 1 {
		return n, errors.New("network needs a name")
	}
	n.name = fs.Arg(0)
	n.allow = append(allow, sandbox.PresetRules(presets)...)
	if len(n.allow) == 0 {
		n.allow = []string{"*"}
	}
	if _, err := sandbox.ExpandRules(n.allow); err != nil {
		return n, err
	}
	return n, sandbox.ValidName(n.name)
}

// cmClaudeNetwork makes the network and prints docker run's flags for it.
func cmClaudeNetwork(ctx context.Context, args []string, out, errOut io.Writer) error {
	n, err := parseClaudeNetwork(args)
	if err != nil {
		return usageError{err}
	}
	o, err := withClaude(sandbox.Options{Name: n.name, Allow: n.allow}, claudeHost(), errOut)
	if err != nil {
		return err
	}
	c, err := cmmConnect(n.machine)
	if err != nil {
		return err
	}
	defer c.Close()
	net, err := sandbox.CreateNetwork(ctx, c, n.name, o.Allow, o.Creds)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, strings.Join(claudeDockerArgs(net, o.Env), " "))
	return nil
}

// claudeDockerArgs are the network's flags and the placeholder's.
func claudeDockerArgs(net sandbox.Network, env []string) []string {
	args := net.DockerArgs()
	for _, kv := range env {
		args = append(args, "-e", kv)
	}
	return args
}
