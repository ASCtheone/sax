package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/moby/moby/client"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/sandbox"
)

// cmEngine is the Docker API the sax_cm_* and sax_cmm_* tools drive:
// what sax cmm and sax cm sandbox use, plus image and volume listing.
// *client.Client implements it.
type cmEngine interface {
	cmm.Engine
	sandbox.Engine
	ImageList(ctx context.Context, o client.ImageListOptions) (client.ImageListResult, error)
	ImageRemove(ctx context.Context, id string, o client.ImageRemoveOptions) (client.ImageRemoveResult, error)
	VolumeList(ctx context.Context, o client.VolumeListOptions) (client.VolumeListResult, error)
	Close() error
}

var _ cmEngine = (*client.Client)(nil)

// connectEngine is a client for a machine's Docker API; tests replace it
// so they never reach a real engine.
var connectEngine = connectEngineReal

// connectEngineReal connects as sax cmm does: the host engine on Linux,
// else the machine's docker.sock, which must be serving.
func connectEngineReal(name string) (cmEngine, error) {
	sock, err := engineSocket(name)
	if err != nil {
		return nil, err
	}
	if machine.Native(name) {
		if err := machine.CheckSocket(sock, "sax-engine"); err != nil {
			return nil, err
		}
	} else if !machine.Serving(sock) {
		return nil, fmt.Errorf("machine %q is not running (sax_cm_machine_start, or sax cm machine start %s)", name, name)
	}
	c, err := cmm.Connect(machine.Endpoint(sock))
	if err != nil {
		return nil, fmt.Errorf("connect to machine %s: %w", name, err)
	}
	return c, nil
}

// engineSocket is machine name's Docker API socket.
func engineSocket(name string) (string, error) {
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

func errNoMachines(name string) error {
	return fmt.Errorf("no machine %q: on Linux, sax runs containers on this host (machine %s, the sax-engine service); machines are VMs on macOS",
		name, machine.DefaultName)
}

// withEngine runs fn against the call's machine and closes the client.
func withEngine(a toolArgs, fn func(e cmEngine) (any, error)) (any, error) {
	e, err := connectEngine(a.machineName())
	if err != nil {
		return nil, err
	}
	defer e.Close()
	return fn(e)
}

// buildkitAddr is machine name's BuildKit endpoint, as sax cm build uses.
func buildkitAddr(name string) (string, error) {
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
	info, err := m.Status(name)
	if err != nil {
		return "", err
	}
	if info.State != machine.Running || info.Status == nil {
		return "", fmt.Errorf("machine %s is not running", name)
	}
	sock, ok := info.Status.Sockets["buildkitd"]
	if !ok {
		return "", errors.New("machine " + name + " has no BuildKit socket")
	}
	return machine.Endpoint(sock), nil
}

// cmmBuilder builds compose build: services with the sax-build helper on
// the machine's BuildKit, as sax cmm does; its output goes to out.
func cmmBuilder(machineName string, out io.Writer) cmm.Builder {
	return func(ctx context.Context, argv []string) error {
		addr, err := buildkitAddr(machineName)
		if err != nil {
			return err
		}
		exe, _ := os.Executable()
		helper, err := machine.FindBuildHelper(os.Getenv, exe)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, helper, append([]string{"--addr", addr}, argv...)...)
		cmd.Stdout, cmd.Stderr = out, out
		return cmd.Run()
	}
}
