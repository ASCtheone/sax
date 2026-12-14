package vmm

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
	"sync"
	"syscall"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
)

// Timeouts for a VM coming up.
var (
	socketTimeout = 5 * time.Second
	helloTimeout  = 10 * time.Second
)

// kernelArgs keep the guest kernel quiet and fast to boot, and make a guest
// panic or reboot end the VM.
// Hotplugged memory comes online by itself.
const kernelArgs = "console=hvc0 quiet panic=-1 reboot=k i8042.noaux i8042.nomux i8042.nopnp i8042.dumbkbd memhp_default_state=online"

// hotplugAlign is the unit hotplugged memory is reserved in.
const hotplugAlign = 128

// NIC is a tap device the VM gets as a virtio-net card with this MAC.
type NIC struct {
	Tap *os.File
	MAC string
}

// Spec is one VM.
type Spec struct {
	Dir      string // state: sockets, console log (keep it short: socket paths max 108)
	ShareDir string // shared with the guest over virtio-fs
	Initrd   string
	NICs     []NIC
}

// VM is a running VM: virtiofsd and Cloud Hypervisor.
type VM struct {
	vsock string
	vfsd  *exec.Cmd
	clh   *exec.Cmd
	done  chan struct{}
	once  sync.Once
	err   error
}

// VirtiofsdArgs shares dir with the guest. The namespace sandbox confines
// virtiofsd to dir, so a guest's symlinks can't reach the host.
func VirtiofsdArgs(sock, dir string) []string {
	return []string{
		"--socket-path=" + sock, "--shared-dir=" + dir,
		"--cache=auto", "--announce-submounts", "--sandbox=namespace", "--seccomp=kill", "--log-level=error",
	}
}

// CLHArgs is Cloud Hypervisor's command line. Tap fds are passed from fd 3.
func CLHArgs(c Config, s Spec, fsSock, vsock string) []string {
	args := []string{
		"--kernel", c.Kernel, "--initramfs", s.Initrd, "--cmdline", kernelArgs,
		"--cpus", fmt.Sprintf("boot=%d,max=%d", c.CPUs, max(c.MaxCPUs, c.CPUs)),
		"--memory", memoryArg(c),
		"--api-socket", "path=" + APISocket(s.Dir),
		"--fs", "tag=" + proto.ShareTag + ",socket=" + fsSock,
		"--vsock", "cid=3,socket=" + vsock,
		"--console", "file=" + filepath.Join(s.Dir, "console.log"), "--serial", "off",
	}
	for i, n := range s.NICs {
		args = append(args, "--net", fmt.Sprintf("fd=%d,mac=%s", 3+i, n.MAC))
	}
	return args
}

// memoryArg sizes the guest's memory, with room to hotplug (virtio-mem)
// up to MaxMemoryMiB.
func memoryArg(c Config) string {
	arg := "size=" + strconv.Itoa(c.MemoryMiB) + "M,shared=on"
	if extra := (c.MaxMemoryMiB - c.MemoryMiB) / hotplugAlign * hotplugAlign; extra > 0 {
		arg += fmt.Sprintf(",hotplug_method=virtio-mem,hotplug_size=%dM", extra)
	}
	return arg
}

// APISocket is where a VM's Cloud Hypervisor serves its API.
func APISocket(dir string) string { return filepath.Join(dir, "api.sock") }

// Start boots a VM and returns it with the control connection the guest
// opened once its agent was up.
func Start(ctx context.Context, c Config, s Spec) (*VM, net.Conn, error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, nil, err
	}
	fsSock := filepath.Join(s.Dir, "fs.sock")
	vm := &VM{vsock: filepath.Join(s.Dir, "vsock.sock"), done: make(chan struct{})}
	hello, err := Listen(vm.vsock, proto.HelloPort)
	if err != nil {
		return nil, nil, err
	}
	defer hello.Close()

	vm.vfsd = exec.Command(c.Virtiofsd, VirtiofsdArgs(fsSock, s.ShareDir)...)
	vfsdLog := logFile(s.Dir, "virtiofsd.log")
	vm.vfsd.Stderr = vfsdLog
	err = vm.vfsd.Start()
	closeLog(vfsdLog) // the child has its own descriptor
	if err != nil {
		return nil, nil, fmt.Errorf("start virtiofsd: %w", err)
	}
	vfsdDone := make(chan error, 1)
	go func() { vfsdDone <- vm.vfsd.Wait() }()
	if err := waitSocket(ctx, fsSock, vfsdDone); err != nil {
		_ = vm.vfsd.Process.Kill()
		return nil, nil, fmt.Errorf("virtiofsd: %w", err)
	}

	vm.clh = exec.Command(c.CloudHypervisor, CLHArgs(c, s, fsSock, vm.vsock)...)
	clhLog := logFile(s.Dir, "cloud-hypervisor.log")
	vm.clh.Stderr = clhLog
	for _, n := range s.NICs {
		vm.clh.ExtraFiles = append(vm.clh.ExtraFiles, n.Tap)
	}
	err = vm.clh.Start()
	closeLog(clhLog)
	if err != nil {
		_ = vm.vfsd.Process.Kill()
		return nil, nil, fmt.Errorf("start cloud-hypervisor: %w", err)
	}
	go vm.reap(vfsdDone)
	go capLogs(s.Dir, logCap, logInterval, vm.done)

	ctl, err := accept(ctx, hello, vm.done)
	if err != nil {
		vm.Kill()
		return nil, nil, fmt.Errorf("%w%s", err, consoleTail(s.Dir))
	}
	return vm, ctl, nil
}

// reap waits for the VMM; when it exits virtiofsd goes too.
func (vm *VM) reap(vfsdDone chan error) {
	vm.err = vm.clh.Wait()
	_ = vm.vfsd.Process.Signal(syscall.SIGTERM)
	select {
	case <-vfsdDone:
	case <-time.After(2 * time.Second):
		_ = vm.vfsd.Process.Kill()
		<-vfsdDone
	}
	close(vm.done)
}

// Pid is the VMM's host pid.
func (vm *VM) Pid() int { return vm.clh.Process.Pid }

// VirtiofsdPid is virtiofsd's host pid.
func (vm *VM) VirtiofsdPid() int { return vm.vfsd.Process.Pid }

// Done is closed once the VM and virtiofsd are gone.
func (vm *VM) Done() <-chan struct{} { return vm.done }

// Vsock is the hybrid vsock socket, for Dial.
func (vm *VM) Vsock() string { return vm.vsock }

// Kill ends the VM now and waits for it.
func (vm *VM) Kill() {
	vm.once.Do(func() { _ = vm.clh.Process.Kill() })
	<-vm.done
}

func waitSocket(ctx context.Context, sock string, exited chan error) error {
	deadline := time.After(socketTimeout)
	for {
		if fi, err := os.Stat(sock); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return nil
		}
		select {
		case err := <-exited:
			exited <- err
			return fmt.Errorf("exited before its socket was ready: %v", err)
		case <-deadline:
			return errors.New("socket not ready in time")
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

func accept(ctx context.Context, l net.Listener, vmDone <-chan struct{}) (net.Conn, error) {
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() { c, err := l.Accept(); ch <- res{c, err} }()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-vmDone:
		return nil, errors.New("the VM exited before its agent was up")
	case <-time.After(helloTimeout):
		return nil, errors.New("the VM's agent did not come up in time")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func logFile(dir, name string) *os.File {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	return f
}

func closeLog(f *os.File) {
	if f != nil {
		f.Close()
	}
}

// The logs live on /run, which is memory: the guest writes the console as
// it likes, so each log is emptied once it passes logCap. A writer without
// O_APPEND keeps its offset and leaves a hole, which takes no memory.
const (
	logCap      int64 = 1 << 20
	logInterval       = 2 * time.Second
)

var logNames = []string{"console.log", "virtiofsd.log", "cloud-hypervisor.log"}

func capLogs(dir string, limit int64, every time.Duration, done <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			for _, n := range logNames {
				p := filepath.Join(dir, n)
				if fi, err := os.Stat(p); err == nil && fi.Size() > limit {
					_ = os.Truncate(p, 0)
				}
			}
		}
	}
}

// consoleTail is the end of the guest console, for an error message.
func consoleTail(dir string) string {
	const tail = 2048
	f, err := os.Open(filepath.Join(dir, "console.log"))
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > tail {
		_, _ = f.Seek(-tail, io.SeekEnd)
	}
	b, _ := io.ReadAll(io.LimitReader(f, tail))
	if len(b) == 0 {
		return ""
	}
	return " (guest console: " + strings.TrimSpace(string(b)) + ")"
}
