//go:build linux

// The manager follows containerd's runc shim manager
// (cmd/containerd-shim-runc-v2/manager, Apache-2.0, The containerd Authors).

package shim

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	bootapi "github.com/containerd/containerd/api/runtime/bootstrap/v1"
	"github.com/containerd/containerd/api/types"
	"github.com/containerd/containerd/v2/defaults"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/containerd/v2/pkg/shim"
	"github.com/containerd/errdefs"
	"github.com/containerd/log"
	"golang.org/x/sys/unix"
)

// RuntimeName is the runtime type containerd knows saxvm by.
const RuntimeName = "io.containerd.saxvm.v1"

// Manager starts and cleans up saxvm shims.
type Manager struct{}

func (Manager) Name() string { return RuntimeName }

func newCommand(ctx context.Context, id, address string, debug bool) (*exec.Cmd, error) {
	ns, err := namespaces.NamespaceRequired(ctx)
	if err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	args := []string{"-namespace", ns, "-id", id, "-address", address}
	if debug {
		args = append(args, "-debug")
	}
	cmd := exec.Command(self, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "GOMAXPROCS=4")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}

// Start launches the shim server for one container and returns its address.
func (Manager) Start(ctx context.Context, opts *bootapi.BootstrapParams) (_ *bootapi.BootstrapResult, retErr error) {
	res := &bootapi.BootstrapResult{Version: 3, Protocol: "ttrpc"}
	id := opts.GetInstanceID()
	if cwd, err := os.Getwd(); err == nil {
		id = groupID(cwd, id) // a pod's member: its sandbox's shim
	}
	cmd, err := newCommand(ctx, id, opts.GetContainerdGrpcAddress(), opts.GetLogLevel() <= bootapi.LogLevel_LOG_LEVEL_DEBUG)
	if err != nil {
		return nil, err
	}
	socketDir := opts.GetSocketDir()
	if socketDir == "" {
		socketDir = filepath.Join(defaults.DefaultStateDir, "s")
	}
	address, err := shim.CreateSocketAddress(ctx, socketDir, opts.GetContainerdGrpcAddress(), id, false)
	if err != nil {
		return nil, err
	}
	socket, err := listen(address)
	if err != nil {
		if errors.Is(err, errdefs.ErrAlreadyExists) {
			res.Address = address
			return res, nil
		}
		return nil, err
	}
	defer func() {
		if retErr != nil {
			socket.Close()
			_ = shim.RemoveSocket(address)
		}
	}()
	f, err := socket.File()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			_ = cmd.Process.Kill()
		}
	}()
	go func() { _ = cmd.Wait() }()
	if err := shim.AdjustOOMScore(cmd.Process.Pid); err != nil {
		return nil, fmt.Errorf("adjust the shim's OOM score: %w", err)
	}
	res.Address = address
	return res, nil
}

// listen makes the shim's socket, or reports one already served.
func listen(address string) (*net.UnixListener, error) {
	socket, err := shim.NewSocket(address)
	if err == nil {
		return socket, nil
	}
	if !shim.SocketEaddrinuse(err) {
		return nil, fmt.Errorf("create the shim socket: %w", err)
	}
	if shim.CanConnect(address) {
		return nil, errdefs.ErrAlreadyExists
	}
	if err := shim.RemoveSocket(address); err != nil {
		return nil, fmt.Errorf("remove a stale shim socket: %w", err)
	}
	return shim.NewSocket(address)
}

// Stop cleans up after a shim that is gone: the VM's processes, its mounts
// and its state directory.
func (Manager) Stop(ctx context.Context, id string) (shim.StopStatus, error) {
	ns, err := namespaces.NamespaceRequired(ctx)
	if err != nil {
		return shim.StopStatus{}, err
	}
	dir := StateDir(StateRoot, ns, id)
	for _, name := range []string{"vmm.pid", "virtiofsd.pid"} {
		killPidFile(ctx, filepath.Join(dir, name))
	}
	// only mounts mountinfo lists under the share: nothing the guest
	// wrote there is followed
	for _, d := range []string{filepath.Join(dir, "share"), filepath.Join(dir, membersAlias)} {
		if err := unmountTree(d); err != nil {
			log.G(ctx).WithError(err).Warn("saxvm: could not unmount the shared directory")
		}
	}
	if err := removeState(dir); err != nil {
		log.G(ctx).WithError(err).Warn("saxvm: could not remove the state directory")
	}
	return shim.StopStatus{ExitedAt: time.Now(), ExitStatus: 128 + int(unix.SIGKILL)}, nil
}

// killPidFile kills the process a pid file names, if it is still the VMM or
// virtiofsd (pids get reused).
func killPidFile(ctx context.Context, path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return
	}
	name := strings.TrimSpace(string(comm))
	if name != "cloud-hyperviso" && name != "virtiofsd" && !strings.HasPrefix(name, "cloud-hyperv") {
		log.G(ctx).Warnf("saxvm: pid %d is %q now, not killing it", pid, name)
		return
	}
	_ = unix.Kill(pid, unix.SIGKILL)
}

// Info describes the runtime.
func (Manager) Info(context.Context, io.Reader) (*types.RuntimeInfo, error) {
	return &types.RuntimeInfo{Name: RuntimeName}, nil
}
