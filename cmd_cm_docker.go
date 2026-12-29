//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/cmrun"
	"github.com/asc/sax/internal/machine"
)

// The docker CLI's everyday commands, on a sax machine's engine:
// sax cm ps, logs, stop, start, restart, kill, rm, exec, inspect, images,
// pull and rmi. Their flags are docker's.

const cmDockerUsage = `usage: sax cm ps [-a] [-q]                        containers (-a: stopped too)
       sax cm logs [-f] [-n N] [-t] CONTAINER       its output (-f: follow)
       sax cm stop [-t SECONDS] CONTAINER...        stop (SIGTERM, then SIGKILL)
       sax cm start CONTAINER...
       sax cm restart [-t SECONDS] CONTAINER...
       sax cm kill [-s SIGNAL] CONTAINER...
       sax cm rm [-f] [-v] CONTAINER...             remove (-f: even running)
       sax cm exec [-d] [-i] [-t] [-e K=V] [-u USER] [-w DIR] CONTAINER COMMAND [ARG...]
       sax cm inspect CONTAINER|IMAGE...            the engine's JSON
       sax cm images [-a] [-q]                      images
       sax cm pull IMAGE...                         pull (with sax cm login's login)
       sax cm rmi [-f] IMAGE...                     remove images

Each takes --machine NAME (default: default). CONTAINER is a name, an ID
or an ID prefix.`

// cmDockerEngine is the Docker API these commands use.
type cmDockerEngine interface {
	cmrun.ImageEngine
	cmm.ExecEngine
	ContainerList(ctx context.Context, o client.ContainerListOptions) (client.ContainerListResult, error)
	ContainerInspect(ctx context.Context, id string, o client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerStart(ctx context.Context, id string, o client.ContainerStartOptions) (client.ContainerStartResult, error)
	ContainerStop(ctx context.Context, id string, o client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerRestart(ctx context.Context, id string, o client.ContainerRestartOptions) (client.ContainerRestartResult, error)
	ContainerKill(ctx context.Context, id string, o client.ContainerKillOptions) (client.ContainerKillResult, error)
	ContainerRemove(ctx context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	ContainerLogs(ctx context.Context, id string, o client.ContainerLogsOptions) (client.ContainerLogsResult, error)
	ImageList(ctx context.Context, o client.ImageListOptions) (client.ImageListResult, error)
	ImageRemove(ctx context.Context, ref string, o client.ImageRemoveOptions) (client.ImageRemoveResult, error)
}

// cmExitError carries a command's exit code (an exec's, or 1 when one
// of several containers failed) out to the process.
type cmExitError struct{ code int }

func (e cmExitError) Error() string { return "exit status " + strconv.Itoa(e.code) }

// dockerEngine connects to a machine; tests replace it.
var dockerEngine = func(name string) (cmDockerEngine, error) { return cmmConnect(name) }

// cmDockerCommands are the commands this file serves, by name.
var cmDockerCommands = map[string]func(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error{
	"ps": cmPs, "stop": cmStop, "start": cmStart, "restart": cmRestart, "kill": cmKill, "rm": cmRm,
	"logs": cmLogs, "exec": cmExec, "inspect": cmInspect, "images": cmImages, "pull": cmPull, "rmi": cmRmi,
}

// dockerIO is the terminal these commands work on; tests fill it in.
type dockerIO struct {
	stdin       io.Reader
	out, errOut io.Writer
	stdinTTY    bool
	size        func() (w, h uint, ok bool)
	makeRaw     func() (restore func(), err error)
	now         func() time.Time
}

// cmFlags is a command's flag set with --machine.
func cmFlags(name string, machineName *string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(machineName, "machine", machine.DefaultName, "")
	return fs
}

// machineArg finds --machine among args, so the engine can be reached
// before the command parses the rest.
func machineArg(args []string) string {
	for i, a := range args {
		if a == "--" {
			break
		}
		if v, ok := strings.CutPrefix(a, "--machine="); ok {
			return v
		}
		if a == "--machine" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return machine.DefaultName
}

func doCMDocker(cmd string, args []string, dio dockerIO) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(dio.out, cmDockerUsage)
		return 0
	}
	run := cmDockerCommands[cmd]
	eng, err := dockerEngine(machineArg(args))
	if err != nil {
		fmt.Fprintf(dio.errOut, "sax cm %s: %v\n", cmd, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = run(ctx, eng, args, dio)
	var exit cmExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.code
	case errors.As(err, new(usageError)):
		fmt.Fprintf(dio.errOut, "sax cm %s: %v\n%s\n", cmd, err, cmDockerUsage)
		return 2
	}
	fmt.Fprintf(dio.errOut, "sax cm %s: %v\n", cmd, err)
	return 1
}

// needArgs parses fs and wants at least n positional arguments.
func needArgs(fs *flag.FlagSet, args []string, n int, what string) ([]string, error) {
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return nil, err
	}
	if len(pos) < n {
		return nil, usageError{fmt.Errorf("%s needs %s", fs.Name(), what)}
	}
	return pos, nil
}

func cmPs(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("ps", &m)
	all := fs.Bool("a", false, "")
	fs.BoolVar(all, "all", false, "")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	if _, err := needArgs(fs, args, 0, ""); err != nil {
		return err
	}
	res, err := e.ContainerList(ctx, client.ContainerListOptions{All: *all})
	if err != nil {
		return err
	}
	items := res.Items
	sort.SliceStable(items, func(i, j int) bool { return items[i].Created > items[j].Created })
	if *quiet {
		for _, c := range items {
			fmt.Fprintln(dio.out, shortID(c.ID))
		}
		return nil
	}
	tw := tabwriter.NewWriter(dio.out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "CONTAINER ID\tIMAGE\tCOMMAND\tCREATED\tSTATUS\tPORTS\tNAMES")
	for _, c := range items {
		fmt.Fprintf(tw, "%s\t%s\t%q\t%s\t%s\t%s\t%s\n", shortID(c.ID), c.Image, truncate(c.Command, 20),
			ago(dio.now(), c.Created), c.Status, portsOf(c.Ports), strings.TrimPrefix(strings.Join(c.Names, ","), "/"))
	}
	return tw.Flush()
}

// shortID is docker's 12-character ID.
func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// ago is docker's "5 minutes ago".
func ago(now time.Time, unix int64) string {
	d := now.Sub(time.Unix(unix, 0))
	switch {
	case d < time.Second:
		return "Less than a second ago"
	case d < time.Minute:
		return plural(int(d.Seconds()), "second") + " ago"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute") + " ago"
	case d < 48*time.Hour:
		return plural(int(d.Hours()), "hour") + " ago"
	case d < 14*24*time.Hour:
		return plural(int(d.Hours()/24), "day") + " ago"
	}
	return plural(int(d.Hours()/24/7), "week") + " ago"
}

func plural(n int, unit string) string {
	if n == 1 {
		article := "a"
		if unit == "hour" {
			article = "an"
		}
		return article + " " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

// portsOf is docker ps's PORTS: 0.0.0.0:8080->80/tcp, 53/udp.
func portsOf(ps []container.PortSummary) string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		if p.PublicPort == 0 {
			out = append(out, fmt.Sprintf("%d/%s", p.PrivatePort, p.Type))
			continue
		}
		ip := "0.0.0.0"
		if p.IP.IsValid() {
			ip = p.IP.String()
			if p.IP.Is6() {
				ip = "[" + ip + "]"
			}
		}
		out = append(out, fmt.Sprintf("%s:%d->%d/%s", ip, p.PublicPort, p.PrivatePort, p.Type))
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// eachContainer runs fn on every named container, printing each name that
// worked, as docker does; any failure fails the command.
func eachContainer(names []string, dio dockerIO, fn func(name string) error) error {
	failed := 0
	for _, n := range names {
		if err := fn(n); err != nil {
			fmt.Fprintf(dio.errOut, "%s: %v\n", n, err)
			failed++
			continue
		}
		fmt.Fprintln(dio.out, n)
	}
	if failed > 0 {
		return cmExitError{1}
	}
	return nil
}

// timeoutFlag adds docker's -t/--time/--timeout SECONDS (unset: -1).
func timeoutFlag(fs *flag.FlagSet) *int {
	t := fs.Int("t", -1, "")
	fs.IntVar(t, "time", -1, "")
	fs.IntVar(t, "timeout", -1, "")
	return t
}

func secondsOrNil(t int) *int {
	if t < 0 {
		return nil
	}
	return &t
}

func cmStop(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("stop", &m)
	t := timeoutFlag(fs)
	names, err := needArgs(fs, args, 1, "a container")
	if err != nil {
		return err
	}
	return eachContainer(names, dio, func(n string) error {
		_, err := e.ContainerStop(ctx, n, client.ContainerStopOptions{Timeout: secondsOrNil(*t)})
		return err
	})
}

func cmStart(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	names, err := needArgs(cmFlags("start", &m), args, 1, "a container")
	if err != nil {
		return err
	}
	return eachContainer(names, dio, func(n string) error {
		_, err := e.ContainerStart(ctx, n, client.ContainerStartOptions{})
		return err
	})
}

func cmRestart(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("restart", &m)
	t := timeoutFlag(fs)
	names, err := needArgs(fs, args, 1, "a container")
	if err != nil {
		return err
	}
	return eachContainer(names, dio, func(n string) error {
		_, err := e.ContainerRestart(ctx, n, client.ContainerRestartOptions{Timeout: secondsOrNil(*t)})
		return err
	})
}

func cmKill(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("kill", &m)
	sig := fs.String("s", "", "")
	fs.StringVar(sig, "signal", "", "")
	names, err := needArgs(fs, args, 1, "a container")
	if err != nil {
		return err
	}
	return eachContainer(names, dio, func(n string) error {
		_, err := e.ContainerKill(ctx, n, client.ContainerKillOptions{Signal: *sig})
		return err
	})
}

func cmRm(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("rm", &m)
	force := fs.Bool("f", false, "")
	fs.BoolVar(force, "force", false, "")
	vols := fs.Bool("v", false, "")
	fs.BoolVar(vols, "volumes", false, "")
	names, err := needArgs(fs, args, 1, "a container")
	if err != nil {
		return err
	}
	return eachContainer(names, dio, func(n string) error {
		_, err := e.ContainerRemove(ctx, n, client.ContainerRemoveOptions{Force: *force, RemoveVolumes: *vols})
		return err
	})
}

func cmInspect(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	names, err := needArgs(cmFlags("inspect", &m), args, 1, "a container or an image")
	if err != nil {
		return err
	}
	out := make([]json.RawMessage, 0, len(names))
	var missing []string
	for _, n := range names {
		if c, err := e.ContainerInspect(ctx, n, client.ContainerInspectOptions{}); err == nil {
			out = append(out, c.Raw)
			continue
		}
		img, err := e.ImageInspect(ctx, n)
		if err != nil {
			missing = append(missing, n)
			continue
		}
		b, err := json.Marshal(img.InspectResponse)
		if err != nil {
			return err
		}
		out = append(out, b)
	}
	b, err := json.MarshalIndent(out, "", "    ")
	if err != nil {
		return err
	}
	fmt.Fprintln(dio.out, string(b))
	if len(missing) > 0 {
		return fmt.Errorf("no such container or image: %s", strings.Join(missing, ", "))
	}
	return nil
}
