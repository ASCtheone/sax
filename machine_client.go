//go:build !sax_core && !sax_vm

package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/machine"
	"github.com/moby/moby/client"
)

// Helpers the term module (sax cmm) and the cm module (sax cm) share: a
// machine's Docker API and BuildKit, and flag plumbing.

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

type usageError struct{ error }

// parseInterspersed parses flags anywhere among the positional args, as
// docker compose (cobra) does: up web -d, up -d web --force-recreate.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, usageError{err}
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos, args = append(pos, args[0]), args[1:]
	}
}

// errMachineDown marks errors a running machine would not have.
var errMachineDown = errors.New("machine")

// cmmSocket is a machine's Docker API socket; tests point it elsewhere so
// they never drive a real machine.
var cmmSocket = cmmSocketReal

// cmmSocketReal is machine name's Docker API socket: the host engine's on
// Linux, else in the machine's directory.
func cmmSocketReal(name string) (string, error) {
	if machine.Native(name) {
		sock, _ := machine.NativeSockets()
		return sock, nil
	}
	if machine.NativeOnly() {
		return "", errNoMachines(name)
	}
	m, err := machine.NewManager()
	if err != nil {
		return "", err
	}
	return machine.DockerSocket(m.Dir(name), name), nil
}

// cmmConnect is a client for machine name's Docker API; errMachineDown
// marks a machine or engine that is not running.
func cmmConnect(name string) (*client.Client, error) {
	sock, err := cmmSocket(name)
	if err != nil {
		return nil, err
	}
	if machine.Native(name) {
		if err := machine.CheckSocket(sock, "sax-engine"); errors.Is(err, machine.ErrNotRunning) {
			return nil, fmt.Errorf("%w: %w", errMachineDown, err) // view tabs wait for it
		} else if err != nil {
			return nil, err // no access: waiting does not help
		}
	} else if !machine.Serving(sock) {
		return nil, fmt.Errorf("%w: %q is not running (sax cm machine start %s)", errMachineDown, name, name)
	}
	c, err := cmm.Connect(machine.Endpoint(sock))
	if err != nil {
		return nil, fmt.Errorf("%w: connect to %s: %w", errMachineDown, name, err)
	}
	return c, nil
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

// machineBuildkit is the BuildKit address of machine name: the host's
// sax-buildkitd on Linux, else the running machine's.
func machineBuildkit(name string) (string, error) {
	if machine.Native(name) {
		_, sock := machine.NativeSockets()
		if err := machine.CheckSocket(sock, "sax-buildkitd"); err != nil {
			return "", err
		}
		return "unix://" + sock, nil
	}
	if machine.NativeOnly() {
		return "", errNoMachines(name)
	}
	m, err := machine.NewManager()
	if err != nil {
		return "", err
	}
	return buildkitAddr(m, name)
}

// errNoMachines is the answer to a machine name other than the default on
// an OS without machines.
func errNoMachines(name string) error {
	return fmt.Errorf("no machine %q: on Linux, sax runs containers on this host (machine %s, the sax-engine service); machines are VMs on macOS",
		name, machine.DefaultName)
}

// buildkitAddr is the BuildKit socket of the running machine name.
func buildkitAddr(m *machine.Manager, name string) (string, error) {
	info, err := m.Status(name)
	if err != nil {
		return "", err
	}
	if info.State != machine.Running || info.Status == nil {
		return "", fmt.Errorf("machine %s is not running: start it with sax cm machine start %s", name, name)
	}
	sock, ok := info.Status.Sockets["buildkitd"]
	if !ok {
		return "", fmt.Errorf("machine %s has no BuildKit socket (was it started with containers enabled?)", name)
	}
	return machine.Endpoint(sock), nil
}
