//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asc/sax/engine/saxvm/proto"
)

// Init mode (proto.InitSystemd) runs a container whose first process is an
// init system, systemd, the way it expects to run: as PID 1 of its own PID
// namespace, with its own /proc, a writable cgroup2 tree rooted at its own
// cgroup, and /run on tmpfs. The agent stays PID 1 of the VM, for exec,
// signals and the control channel. The init gets new PID, mount and cgroup
// namespaces; an exec joins all three, so it sees what systemd sees.
//
// An exec stays outside systemd's cgroup tree: once systemd delegates
// controllers below its root, cgroup v2 refuses processes there.

// cgroupDir is the VM's cgroup2 mount once the root is switched (a
// variable for tests).
var cgroupDir = "/sys/fs/cgroup"

const (
	// initCgroupName is the init's cgroup: the root of its namespace
	initCgroupName = "container"
	// containerEnv is how systemd learns it runs in a container (it then
	// skips what belongs to real hardware: udev, getty on ttys...)
	containerEnv = "container=sax"
	// initReadyFd is, in the init's helper, the pipe it closes by
	// exec'ing the init (close on exec), or by failing
	initReadyFd = 4
	// joinMntFd and joinCgroupFd are, in an exec's helper, the init's
	// mount and cgroup namespaces
	joinMntFd    = 4
	joinCgroupFd = 5
	// initReadyTimeout bounds how long an exec waits for the init's mounts
	initReadyTimeout = 30 * time.Second
	// sigRTMin3 is SIGRTMIN+3 as glibc numbers it: systemd's clean halt
	sigRTMin3 = 37
)

// initMounts are the container's mounts for init mode: its cgroup mount
// writable, since an init manages its own tree (inside the VM, which is the
// boundary).
func initMounts(ms []proto.Mount) []proto.Mount {
	out := make([]proto.Mount, len(ms))
	for i, m := range ms {
		if !m.Bind && (m.Type == "cgroup" || m.Type == "cgroup2") {
			m.Options = slices.DeleteFunc(slices.Clone(m.Options), func(o string) bool { return o == "ro" })
		}
		out[i] = m
	}
	return out
}

// prepareInitCgroup makes the init's cgroup under dir and hands it every
// controller the VM's kernel has.
func prepareInitCgroup(dir string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil || st.Type != unix.CGROUP2_SUPER_MAGIC {
		return fmt.Errorf("init mode needs cgroup2 at %s", dir)
	}
	if _, err := os.Stat("/proc/self/ns/cgroup"); err != nil {
		return errors.New("init mode needs a guest kernel with cgroup namespaces (CONFIG_CGROUP_NS)")
	}
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.controllers"))
	if err != nil {
		return err
	}
	for _, c := range strings.Fields(string(b)) {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte("+"+c), 0); err != nil {
			logf("init mode: controller %s: %v", c, err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, initCgroupName), 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("init cgroup: %w", err)
	}
	return nil
}

// initSpec is what the init's helper sets up in its new namespaces.
type initSpec struct {
	// the container's masked and read-only paths under /proc, applied
	// again on the init's own /proc
	Masked   []string `json:"masked,omitempty"`
	Readonly []string `json:"readonly,omitempty"`
}

func procPaths(ps []string) []string {
	var out []string
	for _, p := range ps {
		if p == "/proc" || strings.HasPrefix(p, "/proc/") {
			out = append(out, p)
		}
	}
	return out
}

// initNS is an init-mode container's namespaces, once its init runs.
type initNS struct {
	mode  string
	ready chan struct{} // closed once the init exec'd (or failed to)
	// set before ready is closed
	pid             int
	systemd         bool
	pidNS, mntNS    *os.File
	cgNS            *os.File
	err             error
	masked, roPaths []string
}

func newInitNS(mode string, masked, ro []string) *initNS {
	return &initNS{mode: mode, ready: make(chan struct{}), masked: procPaths(masked), roPaths: procPaths(ro)}
}

// prepareInit makes cmd the init's helper: new PID, mount and cgroup
// namespaces, rooted in the init's cgroup, and a ready pipe.
func (n *initNS) prepareInit(cmd *exec.Cmd, spec *execSpec) (cleanup func(), err error) {
	cg, err := os.Open(filepath.Join(cgroupDir, initCgroupName))
	if err != nil {
		return nil, fmt.Errorf("init cgroup: %w", err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		cg.Close()
		return nil, err
	}
	cmd.SysProcAttr.Cloneflags |= unix.CLONE_NEWPID | unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP
	cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(cg.Fd())
	cmd.ExtraFiles = append(cmd.ExtraFiles, w) // initReadyFd
	spec.Init = &initSpec{Masked: n.masked, Readonly: n.roPaths}
	if !hasEnv(spec.Req.Env, "container") {
		spec.Req.Env = append(slices.Clone(spec.Req.Env), containerEnv)
	}
	return func() {
		cg.Close()
		w.Close()
		if cmd.Process == nil {
			r.Close()
			n.fail(errors.New("the init did not start"))
			return
		}
		go n.await(cmd.Process.Pid, r)
	}, nil
}

// await waits for the init's helper to exec (or die), then opens its
// namespaces for execs.
func (n *initNS) await(pid int, ready *os.File) {
	_, _ = io.Copy(io.Discard, ready)
	ready.Close()
	n.pid = pid
	open := func(ns string) *os.File {
		f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/ns/" + ns)
		if err != nil && n.err == nil {
			n.err = fmt.Errorf("the init's %s namespace: %w", ns, err)
		}
		return f
	}
	n.pidNS, n.mntNS, n.cgNS = open("pid"), open("mnt"), open("cgroup")
	n.systemd = isSystemd(pid)
	close(n.ready)
}

// runsSystemd says whether the init, once it exec'd, is systemd.
func (n *initNS) runsSystemd() bool {
	select {
	case <-n.ready:
		return n.err == nil && n.systemd
	default:
		return false
	}
}

func (n *initNS) fail(err error) {
	n.err = err
	close(n.ready)
}

// wait is the init's namespaces, once it runs.
func (n *initNS) wait(timeout time.Duration) error {
	select {
	case <-n.ready:
		return n.err
	case <-time.After(timeout):
		return errors.New("the container's init has not started")
	}
}

// prepareJoin makes cmd an exec's helper that joins the init's mount and
// cgroup namespaces; start puts it in the init's PID namespace.
func (n *initNS) prepareJoin(cmd *exec.Cmd, spec *execSpec) error {
	if err := n.wait(initReadyTimeout); err != nil {
		return err
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, n.mntNS, n.cgNS) // joinMntFd, joinCgroupFd
	spec.Join = true
	return nil
}

// startIn starts cmd in the init's PID namespace: from a thread of its own
// that joins it (setns sets the namespace of the thread's children), which
// then ends with its goroutine, as it stays locked.
func (n *initNS) startIn(cmd *exec.Cmd) error {
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // never unlocked: the thread is spent
		if err := unix.Setns(int(n.pidNS.Fd()), unix.CLONE_NEWPID); err != nil {
			errc <- fmt.Errorf("join the init's PID namespace: %w", err)
			return
		}
		errc <- startTracked(cmd)
	}()
	return <-errc
}

// isSystemd says whether pid runs systemd (by its executable's name).
func isSystemd(pid int) bool {
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	return err == nil && path.Base(strings.TrimSuffix(exe, " (deleted)")) == "systemd"
}

// stopSignal is what a signal to the init becomes: SIGTERM, Docker's stop
// signal, makes systemd re-execute itself; its halt is SIGRTMIN+3.
func stopSignal(sig int32, systemd bool) int32 {
	if systemd && sig == int32(unix.SIGTERM) {
		return sigRTMin3
	}
	return sig
}

// enterInit runs in the init's helper, PID 1 of its new namespaces: it
// mounts what an init needs, in its own mount namespace.
func (s *initSpec) enter() error {
	unix.CloseOnExec(initReadyFd)
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("init mounts: %w", err)
	}
	// the VM's /proc shows the VM's PID namespace: the init gets its own
	if err := unix.Unmount("/proc", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("init /proc: %w", err)
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("init /proc: %w", err)
	}
	if err := maskPaths("/", s.Masked, "/dev/null"); err != nil {
		return err
	}
	if err := readonlyPaths("/", s.Readonly); err != nil {
		return err
	}
	// the cgroup tree as the init's namespace sees it, writable
	if err := unix.Unmount(cgroupDir, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("init cgroup: %w", err)
	}
	if err := unix.Mount("cgroup2", cgroupDir, "cgroup2", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("init cgroup: %w", err)
	}
	for _, m := range []struct {
		dir   string
		flags uintptr
		data  string
	}{
		{"/run", unix.MS_NOSUID | unix.MS_NODEV, "mode=755"},
		{"/run/lock", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, "mode=1777,size=5m"},
	} {
		if err := os.MkdirAll(m.dir, 0o755); err != nil {
			return err
		}
		if err := unix.Mount("tmpfs", m.dir, "tmpfs", m.flags, m.data); err != nil {
			return fmt.Errorf("init %s: %w", m.dir, err)
		}
	}
	return nil
}

// joinInit runs in an exec's helper: it enters the init's mount and
// cgroup namespaces (its PID namespace it was started in).
func joinInit() error {
	// setns into a mount namespace needs a filesystem context of this
	// thread's own; exec keeps this thread's
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fmt.Errorf("join the init: %w", err)
	}
	for _, ns := range []struct {
		fd   int
		kind int
		name string
	}{{joinMntFd, unix.CLONE_NEWNS, "mount"}, {joinCgroupFd, unix.CLONE_NEWCGROUP, "cgroup"}} {
		if err := unix.Setns(ns.fd, ns.kind); err != nil {
			return fmt.Errorf("join the init's %s namespace: %w", ns.name, err)
		}
		unix.Close(ns.fd)
	}
	return nil
}
