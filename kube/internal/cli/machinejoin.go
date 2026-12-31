package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/asc/sax/kube/internal/join"
)

// A Mac is a node through a sax machine: sax k join on the Mac puts the
// Linux sax-k in the machine (on its data disk) and runs the join there,
// which installs the node agent as one of the machine's services. The
// agent runs pods on the machine's engine. Other nodes can't reach the
// machine (it is behind the Mac's NAT), so it joins behind NAT: it reaches
// them, and they it through the WireGuard tunnel it opens.

const (
	// machineBinary is where the Linux sax-k goes in the machine.
	machineBinary = "/var/lib/sax/k/bin/sax-k"
	// machineServiceDir is where the machine's init takes services from.
	machineServiceDir = "/var/lib/sax/services"
	// linuxBinaryName is the Linux sax-k the Mac's package carries.
	linuxBinaryName = "sax-k-linux-arm64"
	// LinuxBinaryEnv names another Linux sax-k to put in the machine.
	LinuxBinaryEnv = "SAX_K_LINUX_BINARY"
	// DefaultMachine is the sax machine a Mac joins with.
	DefaultMachine = "default"
)

// Machine runs commands in a sax machine.
type Machine interface {
	// Running is nil when the machine runs.
	Running(ctx context.Context, name string) error
	// Run runs argv in the machine with stdin, and is its output.
	Run(ctx context.Context, name string, stdin io.Reader, argv ...string) ([]byte, error)
}

// saxMachine is Machine through sax cm machine.
type saxMachine struct{ sax string }

// DefaultMachineRunner is the sax machines of the sax on PATH.
func DefaultMachineRunner() Machine { return saxMachine{sax: "sax"} }

func (m saxMachine) Running(ctx context.Context, name string) error {
	out, err := exec.CommandContext(ctx, m.sax, "cm", "machine", "status", name).CombinedOutput()
	if err != nil {
		return fmt.Errorf("sax machine %s isn't running (start it: sax cm machine start %s): %s", name, name, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m saxMachine) Run(ctx context.Context, name string, stdin io.Reader, argv ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, m.sax, append([]string{"cm", "machine", "ssh", name, "--"}, argv...)...)
	cmd.Stdin = stdin
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

// machineJoin is sax k join on a Mac.
func machineJoin(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	host, _ := e.Host.Hostname()
	name := fs.String("node-name", strings.ToLower(host), "")
	token := fs.String("token", "", "")
	hash := fs.String("ca-cert-hash", "", "")
	extra := fs.String("agent-args", "", "")
	machine := fs.String("machine", DefaultMachine, "")
	controlPlane := fs.Bool("control-plane", false, "")
	var server string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		server, args = args[0], args[1:]
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	if !strings.HasPrefix(server, "https://") || *token == "" || *hash == "" {
		return usageError{errors.New("join https://SERVER:6443 --token TOKEN --ca-cert-hash sha256:HASH [--machine NAME] (sax k init printed it)")}
	}
	if *controlPlane {
		return usageError{errors.New("a Mac joins as a node, not a control-plane server: its sax machine is behind the Mac's NAT")}
	}
	if _, err := join.ParseToken(*token); err != nil {
		return usageError{err}
	}
	for _, a := range append([]string{server, *name, *hash}, strings.Fields(*extra)...) {
		if strings.ContainsAny(a, " \t\n\"'\\$`;&|<>") {
			return usageError{fmt.Errorf("argument %q: no spaces, quotes or shell characters", a)}
		}
	}
	bin, err := linuxBinary(e)
	if err != nil {
		return err
	}
	m := e.Machine
	if m == nil {
		m = DefaultMachineRunner()
	}
	if err := m.Running(ctx, *machine); err != nil {
		return err
	}
	f, err := os.Open(bin)
	if err != nil {
		return err
	}
	defer f.Close()
	dir := filepath.Dir(machineBinary)
	install := fmt.Sprintf("mkdir -p %s && cat > %s.new && chmod 755 %s.new && mv %s.new %s", dir, machineBinary, machineBinary, machineBinary, machineBinary)
	if out, err := m.Run(ctx, *machine, f, "sh", "-c", install); err != nil {
		return fmt.Errorf("put sax-k in machine %s: %w: %s", *machine, err, strings.TrimSpace(string(out)))
	}
	argv := []string{"env", ServiceDirEnv + "=" + machineServiceDir, machineBinary, "join", server, "--token", *token,
		"--ca-cert-hash", *hash, "--node-name", *name, "--behind-nat"}
	if *extra != "" {
		argv = append(argv, "--agent-args", *extra)
	}
	out, err := m.Run(ctx, *machine, nil, argv...)
	if err != nil {
		return fmt.Errorf("join in machine %s: %w: %s", *machine, err, strings.TrimSpace(string(out)))
	}
	fmt.Fprintf(e.Out, "%s", out)
	fmt.Fprintf(e.Out, "this Mac's sax machine %s runs node %s's agent, behind NAT: its pods reach the cluster's, and theirs it, through its tunnel\n", *machine, *name)
	return nil
}

// linuxBinary is the Linux sax-k to put in the machine: $SAX_K_LINUX_BINARY,
// else the one beside this binary or in its package's share/sax/k.
func linuxBinary(e Env) (string, error) {
	if p := e.Getenv(LinuxBinaryEnv); p != "" {
		return p, nil
	}
	exe := e.Host.Executable
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	dir := filepath.Dir(exe)
	for _, p := range []string{filepath.Join(dir, linuxBinaryName), filepath.Join(dir, "..", "share", "sax", "k", linuxBinaryName)} {
		if fileExists(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no %s beside %s or in its package's share/sax/k (or set %s): reinstall the k module (sxp -i k)", linuxBinaryName, exe, LinuxBinaryEnv)
}
