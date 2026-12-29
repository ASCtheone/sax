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
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/modules"
)

const cmUsage = `usage: sax cm build [--machine name] [docker build flags] PATH
                                             build a Dockerfile on the machine's BuildKit
       sax cm run [-d] [--rm] [-it] [-p ...] [-e ...] [-v ...] IMAGE [CMD...]
                                             run one container from an image (docker run)
       sax cm ps|logs|stop|start|restart|kill|rm|exec|inspect  containers, with docker's flags
       sax cm images|pull|rmi               images
       sax cm context [name|ls|rm|default]  point the docker CLI at a machine
       sax cm sandbox run|ls|rm ...         agent sandboxes: egress allow-list, workspace at the same path
       sax cm image new|build|dockerfile|catalog  agent images: languages, tools and agent CLIs
       sax cm monitor [test] [flags]        alert webhooks when containers, the engine or the disk fail
       sax cm login [REGISTRY] [-u USER] [--password-stdin]   save a registry login for pulls
       sax cm logout [REGISTRY]             forget it
       sax cm volume backup VOLUME [-o FILE|-] [--no-pause]   a volume's files as a tar.gz
       sax cm volume restore VOLUME FILE|- [--replace]        fill a volume from a backup
       sax cm machine <command> [name]      container machines (Linux VMs for containers)
       sax cm machine start [name] [--cpus N] [--mem MiB] [--disk GiB] [--no-home]
       sax cm machine stop [name]
       sax cm machine status [name] [--json]
       sax cm machine ls
       sax cm machine ssh [name] [-- cmd args...]   shell, or a command, in the machine
       sax cm machine df [name]                     data disk usage
       sax cm machine rm [name] [-f]                delete it and its data disk (-f: stop first)

short forms: b (build), ctx (context), sb (sandbox), m (machine), img (image),
vol (volume); machine: up (start), down (stop), st (status), sh (ssh). sax cm m st is
sax cm machine status.

name defaults to "default". State lives in ~/.sax/machines/<name>/; with the
machine running, docker.sock there is the Docker API (DOCKER_HOST=unix://...),
and containerd.sock and buildkitd.sock reach the runtimes directly.
--disk applies when the data disk is created. $HOME is shared at the same
path unless --no-home.`

func init() { builtinModules["cm"] = func(args []string) { doCM(args[1:]) } }

// cmAliases and cmMachineAliases are the short forms of cm's commands.
var (
	cmAliases        = map[string]string{"b": "build", "ctx": "context", "sb": "sandbox", "m": "machine", "img": "image", "vol": "volume"}
	cmMachineAliases = map[string]string{"up": "start", "down": "stop", "st": "status", "sh": "ssh"}
)

func doCM(args []string) {
	args = modules.Expand(args, cmAliases)
	if len(args) > 0 && args[0] == "build" {
		os.Exit(cmBuild(args[1:]))
	}
	if len(args) > 0 && args[0] == "sandbox" {
		os.Exit(doCMSandbox(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "image" {
		os.Exit(doCMImage(args[1:], os.Stdout, os.Stderr, cmBuild))
	}
	if len(args) > 0 && args[0] == "monitor" {
		os.Exit(doCMMonitor(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "volume" {
		os.Exit(doCMVolume(args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(args) > 0 && cmDockerCommands[args[0]] != nil {
		os.Exit(doCMDocker(args[0], args[1:], terminalDockerIO()))
	}
	if len(args) > 0 && args[0] == "run" {
		os.Exit(doCMRun(args[1:], terminalRunIO()))
	}
	if len(args) > 0 && (args[0] == "login" || args[0] == "logout") {
		os.Exit(doCMLogin(args[0], args[1:], terminalLoginIO()))
	}
	if len(args) > 0 && args[0] == "context" {
		os.Exit(doCMContext(args[1:], os.Stdout))
	}
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Println(helpText("cm", cmUsage))
		os.Exit(0)
	}
	if len(args) == 0 || args[0] != "machine" {
		fmt.Fprintln(os.Stderr, helpText("cm", cmUsage))
		os.Exit(2)
	}
	os.Exit(doCMMachine(args[1:], os.Stdout))
}

func doCMMachine(args []string, out io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, helpText("cm", cmUsage))
		return 2
	}
	args = modules.Expand(args, cmMachineAliases)
	cmd, rest := args[0], args[1:]
	if machine.NativeOnly() {
		return cmNativeMachine(cmd, rest, out)
	}
	m, err := machine.NewManager()
	if err != nil {
		return cmFail(err)
	}
	switch cmd {
	case "start":
		return cmMachineStart(m, rest, out)
	case "stop":
		name, _ := splitMachineName(rest)
		return cmFail(m.Stop(name, machine.StopTimeout()))
	case "status":
		return cmMachineStatus(m, rest, out)
	case "ls", "list":
		return cmMachineList(m, out)
	case "ssh", "shell":
		return cmMachineSSH(m, rest)
	case "df":
		return cmMachineDF(m, rest, out)
	case "rm", "remove":
		return cmMachineRemove(m, rest)
	case machine.WSLDaemonCommand: // the machine's helper on Windows (hidden)
		return cmMachineWSLDaemon(rest)
	case "help", "-h", "--help":
		fmt.Fprintln(out, helpText("cm", cmUsage))
		return 0
	}
	fmt.Fprintf(os.Stderr, "%s: unknown command %q\n%s\n", says("cm", "sax cm machine"), cmd, helpText("cm", cmUsage))
	return 2
}

func cmFail(err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintln(os.Stderr, says("cm", "sax cm machine: "+err.Error()))
	return 1
}

// splitMachineName takes an optional leading machine name off args; a
// "--" separator after it is dropped.
func splitMachineName(args []string) (string, []string) {
	name := machine.DefaultName
	if len(args) > 0 && args[0] != "--" && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return name, args
}

// parseMachineStart reads [name] and the start flags; flags not given keep
// base's values.
func parseMachineStart(args []string, base machine.Config) (string, machine.Config, error) {
	name, rest := splitMachineName(args)
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cpus := fs.Uint("cpus", base.CPUs, "vCPUs")
	mem := fs.Uint64("mem", base.MemMiB, "memory MiB")
	disk := fs.Int64("disk", base.DiskGiB, "data disk GiB")
	noHome := fs.Bool("no-home", !base.ShareHome, "do not share $HOME")
	if err := fs.Parse(rest); err != nil {
		return "", machine.Config{}, err
	}
	if fs.NArg() > 0 {
		return "", machine.Config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	cfg := machine.Config{CPUs: *cpus, MemMiB: *mem, DiskGiB: *disk, ShareHome: !*noHome}
	return name, cfg, nil
}

func cmMachineStart(m *machine.Manager, args []string, out io.Writer) int {
	name, _ := splitMachineName(args)
	if err := machine.ValidName(name); err != nil {
		return cmFail(err)
	}
	base, ok, err := m.LoadConfig(name)
	if err != nil {
		return cmFail(err)
	}
	if !ok {
		base = machine.DefaultConfig()
	}
	name, cfg, err := parseMachineStart(args, base)
	if err != nil {
		return cmFail(err)
	}
	if cur, err := m.Status(name); err == nil && cur.State == machine.Running {
		fmt.Fprintf(out, "machine %s already running (pid %d)\n", name, cur.Status.PID)
		printSockets(out, cur.Status)
		return 0
	}
	if err := machine.EnsureGuest(context.Background(), os.Getenv, out); err != nil {
		return cmFail(err)
	}
	exe, _ := os.Executable()
	assets, err := machine.FindAssets(os.Getenv, exe)
	if err != nil {
		return cmFail(err)
	}
	t0 := time.Now()
	info, err := m.Start(name, cfg, assets, machine.StartTimeout())
	if err != nil {
		return cmFail(err)
	}
	fmt.Fprintf(out, "machine %s running (pid %d, ready in %v)\n", name, info.Status.PID, time.Since(t0).Round(time.Millisecond))
	printSockets(out, info.Status)
	return 0
}

func printSockets(out io.Writer, st *machine.Status) {
	for _, k := range []string{"docker", "containerd", "buildkitd"} {
		if p, ok := st.Sockets[k]; ok {
			fmt.Fprintf(out, "  %-10s %s\n", k, machine.Endpoint(p))
		}
	}
}

func cmMachineStatus(m *machine.Manager, args []string, out io.Writer) int {
	name, rest := splitMachineName(args)
	asJSON := len(rest) > 0 && rest[0] == "--json"
	info, err := m.Status(name)
	if err != nil {
		return cmFail(err)
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return cmFail(enc.Encode(info))
	}
	if info.State != machine.Running {
		fmt.Fprintf(out, "machine %s: stopped\n", name)
		return 0
	}
	st := info.Status
	fmt.Fprintf(out, "machine %s: running (pid %d, up %v, boot %d ms)\n", name, st.PID,
		time.Since(st.Started).Round(time.Second), st.BootMS)
	fmt.Fprintf(out, "  cpus %d, memory %d MiB\n", st.CPUs, st.MemMiB)
	printSockets(out, st)
	for _, mt := range st.Mounts {
		fmt.Fprintf(out, "  share      %s\n", mt)
	}
	return 0
}

func cmMachineList(m *machine.Manager, out io.Writer) int {
	list, err := m.List()
	if err != nil {
		return cmFail(err)
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tCPUS\tMEMORY\tDISK")
	for _, i := range list {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d MiB\t%d GiB\n", i.Name, i.State, i.Config.CPUs, i.Config.MemMiB, i.Config.DiskGiB)
	}
	return cmFail(tw.Flush())
}

// cmMachineSSH runs the helper's attach mode with the terminal passed through.
func cmMachineSSH(m *machine.Manager, args []string) int {
	name, rest := splitMachineName(args)
	info, err := m.Status(name)
	if err != nil {
		return cmFail(err)
	}
	if info.State != machine.Running {
		return cmFail(fmt.Errorf("machine %s is not running (sax cm machine start %s)", name, name))
	}
	exe, _ := os.Executable()
	assets, err := machine.FindAssets(os.Getenv, exe)
	if err != nil && assets.Helper == "" {
		return cmFail(err)
	}
	path, cmdArgs := machine.ShellCommand(name, assets, m.Dir(name), rest)
	cmd := exec.Command(path, cmdArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return cmFail(err)
	}
	return 0
}

func cmMachineDF(m *machine.Manager, args []string, out io.Writer) int {
	name, _ := splitMachineName(args)
	size, used, err := m.DiskUsage(name)
	if err != nil {
		return cmFail(err)
	}
	fmt.Fprintf(out, "data disk %s: %s used on the host of %s (sparse)\n",
		m.DiskPath(name), humanBytes(used), humanBytes(size))
	return 0
}

func cmMachineRemove(m *machine.Manager, args []string) int {
	name, rest := splitMachineName(args)
	force := len(rest) > 0 && rest[0] == "-f"
	if force {
		if err := m.Stop(name, machine.StopTimeout()); err != nil {
			return cmFail(err)
		}
	}
	return cmFail(m.Remove(name))
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// cmMachineWSLDaemon runs a machine's helper on Windows; sax cm machine
// start spawns it (machine.BuildArgs).
func cmMachineWSLDaemon(args []string) int {
	fs := flag.NewFlagSet(machine.WSLDaemonCommand, flag.ContinueOnError)
	state := fs.String("state", "", "machine directory")
	name := fs.String("name", "", "machine name")
	image := fs.String("image", "", "distro tarball (sax-wsl-ARCH.tar.gz)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *state == "" || *name == "" || *image == "" {
		fmt.Fprintln(os.Stderr, "sax cm machine wsl-daemon: -state, -name and -image are required")
		return 2
	}
	return cmFail(machine.RunWSLDaemon(*state, *name, *image))
}
