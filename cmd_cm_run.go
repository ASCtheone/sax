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
	"regexp"
	"strings"
	"syscall"

	"github.com/moby/moby/client"
	"golang.org/x/term"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/cmrun"
	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/regauth"
)

const cmRunUsage = `usage: sax cm run [OPTIONS] IMAGE [COMMAND [ARG...]]

Run one container from an image, as docker run does, with no compose file
and no docker CLI. It pulls the image when it is missing, with the login
sax cm login saved for its registry.

options:
  -d, --detach             run in the background and print the container ID
      --rm                 remove the container when it exits
  -i, --interactive        keep stdin open
  -t, --tty                give it a terminal (-it for a shell)
      --name NAME          the container's name
  -p, --publish SPEC       publish a port: [[ip:]host:]container[/proto]
  -e, --env KEY=VALUE      set a variable; a bare KEY takes this shell's value
  -v, --volume SRC:DST     bind a path or a named volume, with :ro for read-only
  -l, --label KEY=VALUE    add a label
      --network NET        join a network
  -u, --user USER[:GROUP]  run as this user
  -w, --workdir DIR        the working directory
      --entrypoint CMD     replace the image's entrypoint ("" for none)
      --restart POLICY     no, always, unless-stopped or on-failure[:N]
      --pull POLICY        missing (default), always or never
      --runtime R          the OCI runtime (saxvm: its own VM)
      --isolation vm       the container in its own VM (saxvm)
      --machine NAME       the machine to run on (default: default)

Attached (no -d), its output streams here and sax exits with its exit
code; Ctrl-C stops it. Flags go before IMAGE: what follows is the command.

  sax cm run --rm hello-world
  sax cm run --rm -it alpine sh
  sax cm run -d --name web -p 8080:80 --restart unless-stopped nginx`

// cmRunArgs is a parsed sax cm run.
type cmRunArgs struct {
	spec    cmrun.Spec
	detach  bool
	rm      bool
	pull    string
	machine string
}

// runValueFlags are sax cm run's flags that take a value.
var runValueFlags = map[string]bool{"name": true, "p": true, "publish": true, "e": true, "env": true,
	"v": true, "volume": true, "l": true, "label": true, "network": true, "u": true, "user": true,
	"w": true, "workdir": true, "entrypoint": true, "restart": true, "pull": true, "machine": true,
	"runtime": true, "isolation": true}

// shortCombo is a run of docker's single-letter switches: -it, -dit.
var shortCombo = regexp.MustCompile(`^-[dit]{2,}$`)

// expandShortFlags splits -it into -i -t, up to IMAGE (after it, every
// argument is the command's).
func expandShortFlags(args []string) []string {
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || !strings.HasPrefix(a, "-") || a == "-" {
			return append(out, args[i:]...)
		}
		if shortCombo.MatchString(a) {
			for _, c := range a[1:] {
				out = append(out, "-"+string(c))
			}
			continue
		}
		out = append(out, a)
		name := strings.TrimLeft(a, "-")
		if runValueFlags[name] && !strings.Contains(a, "=") && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

func parseCMRun(args []string) (cmRunArgs, error) {
	var a cmRunArgs
	var publish, env, volumes, labels multiFlag
	entrypoint := "\x00"
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, n := range []string{"d", "detach"} {
		fs.BoolVar(&a.detach, n, false, "")
	}
	for _, n := range []string{"i", "interactive"} {
		fs.BoolVar(&a.spec.Interactive, n, false, "")
	}
	for _, n := range []string{"t", "tty"} {
		fs.BoolVar(&a.spec.TTY, n, false, "")
	}
	fs.BoolVar(&a.rm, "rm", false, "")
	for n, v := range map[string]*multiFlag{"p": &publish, "publish": &publish, "e": &env, "env": &env,
		"v": &volumes, "volume": &volumes, "l": &labels, "label": &labels} {
		fs.Var(v, n, "")
	}
	for n, v := range map[string]*string{"name": &a.spec.Name, "network": &a.spec.Network, "u": &a.spec.User,
		"user": &a.spec.User, "w": &a.spec.WorkDir, "workdir": &a.spec.WorkDir, "restart": &a.spec.Restart,
		"pull": &a.pull, "entrypoint": &entrypoint, "runtime": &a.spec.Runtime, "isolation": &a.spec.Isolation} {
		fs.StringVar(v, n, *v, "")
	}
	fs.StringVar(&a.machine, "machine", machine.DefaultName, "")
	if err := fs.Parse(expandShortFlags(args)); err != nil {
		return a, usageError{err}
	}
	if fs.NArg() < 1 {
		return a, usageError{errors.New("run needs an image")}
	}
	a.spec.Image, a.spec.Cmd = fs.Arg(0), fs.Args()[1:]
	a.spec.Publish, a.spec.Volumes, a.spec.Labels = publish, volumes, labels
	a.spec.Env = resolveEnv(env, os.LookupEnv)
	if entrypoint != "\x00" {
		a.spec.Entrypoint = []string{}
		if entrypoint != "" {
			a.spec.Entrypoint = []string{entrypoint}
		}
	}
	if a.detach && a.spec.Interactive && !a.spec.TTY {
		return a, usageError{errors.New("-i needs an attached run: drop -d, or use -dit")}
	}
	a.spec.Attach = !a.detach
	a.spec.AutoRemove = a.rm && a.detach
	return a, nil
}

// cmRunEngine is the Docker API sax cm run uses.
type cmRunEngine interface {
	cmrun.ImageEngine
	cmm.AttachEngine
	ContainerCreate(ctx context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	ContainerStop(ctx context.Context, id string, o client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerRemove(ctx context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
}

// runEngine connects to a machine; tests replace it.
var runEngine = func(name string) (cmRunEngine, error) { return cmmConnect(name) }

// runIO is the terminal sax cm run works on; tests fill it in.
type runIO struct {
	stdin        io.Reader
	out, errOut  io.Writer
	stdinTTY     bool
	size         func() (w, h uint, ok bool)
	beforeAttach func() (func(), error) // raw terminal for -t
}

// pullNotice says when an image is pulled, as docker run does.
type pullNotice struct {
	cmRunEngine
	w io.Writer
}

func (p pullNotice) ImagePull(ctx context.Context, ref string, o client.ImagePullOptions) (client.ImagePullResponse, error) {
	fmt.Fprintf(p.w, "Pulling %s...\n", ref)
	return p.cmRunEngine.ImagePull(ctx, ref, o)
}

func doCMRun(args []string, rio runIO) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(rio.out, cmRunUsage)
		return 0
	}
	a, err := parseCMRun(args)
	if err != nil {
		fmt.Fprintf(rio.errOut, "sax cm run: %v\n%s\n", err, cmRunUsage)
		return 2
	}
	if a.spec.Interactive && a.spec.TTY && !rio.stdinTTY {
		fmt.Fprintln(rio.errOut, "sax cm run: the input device is not a TTY: drop -t, or run it in a terminal")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := runCMRun(ctx, a, rio)
	if err != nil {
		fmt.Fprintln(rio.errOut, "sax cm run:", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

func runCMRun(ctx context.Context, a cmRunArgs, rio runIO) (int, error) {
	eng, err := runEngine(a.machine)
	if err != nil {
		return 0, err
	}
	if _, err := cmrun.EnsureImage(ctx, pullNotice{eng, rio.errOut}, a.spec.Image, a.pull, regauth.PullAuthFunc()); err != nil {
		return 0, err
	}
	if a.spec.TTY && rio.size != nil {
		if w, h, ok := rio.size(); ok {
			a.spec.Width, a.spec.Height = w, h
		}
	}
	opts, err := cmrun.CreateOptions(a.spec)
	if err != nil {
		return 0, err
	}
	created, err := eng.ContainerCreate(ctx, opts)
	if err != nil {
		return 0, fmt.Errorf("create: %w", err)
	}
	for _, w := range created.Warnings {
		fmt.Fprintln(rio.errOut, "warning:", w)
	}
	if a.detach {
		if _, err := eng.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
			return 0, fmt.Errorf("start: %w", err)
		}
		fmt.Fprintln(rio.out, created.ID)
		return 0, nil
	}
	o := cmm.AttachOptions{TTY: a.spec.TTY, Interactive: a.spec.Interactive}
	if a.spec.TTY {
		o.BeforeAttach = rio.beforeAttach
	}
	var stdin io.Reader
	if a.spec.Interactive {
		stdin = rio.stdin
	}
	code, err := cmm.RunAttached(ctx, eng, created.ID, o, stdin, rio.out, rio.errOut)
	return code, finishRun(ctx, eng, created.ID, a.rm, err)
}

// finishRun stops a container whose run was interrupted (Ctrl-C), and
// with rm removes it; err is the run's own error.
func finishRun(ctx context.Context, eng cmRunEngine, id string, rm bool, err error) error {
	bg := context.WithoutCancel(ctx)
	if ctx.Err() != nil {
		if _, stopErr := eng.ContainerStop(bg, id, client.ContainerStopOptions{}); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("stop: %w", stopErr))
		}
	}
	if rm {
		if _, rmErr := eng.ContainerRemove(bg, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("remove: %w", rmErr))
		}
	}
	return err
}

// terminalRunIO is runIO on the process's terminal.
func terminalRunIO() runIO {
	in, out := int(os.Stdin.Fd()), int(os.Stdout.Fd())
	return runIO{stdin: os.Stdin, out: os.Stdout, errOut: os.Stderr, stdinTTY: term.IsTerminal(in),
		size: func() (uint, uint, bool) {
			w, h, err := term.GetSize(out)
			return uint(max(w, 0)), uint(max(h, 0)), err == nil
		},
		beforeAttach: func() (func(), error) {
			if !term.IsTerminal(in) {
				return func() {}, nil
			}
			old, err := term.MakeRaw(in)
			if err != nil {
				return nil, fmt.Errorf("raw terminal: %w", err)
			}
			return func() { _ = term.Restore(in, old) }, nil
		}}
}
