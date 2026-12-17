//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/asc/sax/engine/saxvm/seccomp"
)

// The agent runs a container's process through itself: Go can't drop
// capabilities or set no_new_privs between fork and exec, so the child
// re-executes the agent as execName, which applies the process's root,
// credentials and limits, then execs the command in place (same pid).
const (
	execName = "saxvm-exec"
	// execFd is where the helper reads its execSpec (a pipe: a seccomp
	// program can be larger than an environment variable may be)
	execFd = 3
)

// execSelf is how a child reaches the agent's binary.
var execSelf = "/proc/self/exe"

// execSpec is what the helper applies before exec.
type execSpec struct {
	Root string        `json:"root,omitempty"`
	Path string        `json:"path"`
	Req  proto.Request `json:"req"`
	// LastCap is the highest capability the kernel knows: read before
	// the chroot, where /proc may be missing.
	LastCap int `json:"lastCap"`
	// Filter is the container's seccomp filter, if it has one
	Filter *seccomp.Filter `json:"filter,omitempty"`
	// Init sets up an init-mode container's init in its new namespaces;
	// Join has an exec enter them
	Init *initSpec `json:"init,omitempty"`
	Join bool      `json:"join,omitempty"`
}

// IsExec reports whether this process is the exec helper.
func IsExec() bool { return len(os.Args) > 0 && os.Args[0] == execName }

// ExecMain is the helper: it never returns.
func ExecMain() {
	runtime.LockOSThread() // capset is per thread, and exec keeps the caller's
	// not dumpable: until the filter is on, nothing in the container may
	// ptrace the helper (execve makes the program dumpable again)
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		execFail(fmt.Errorf("dumpable: %w", err))
	}
	var s execSpec
	in := os.NewFile(execFd, "exec-spec")
	err := json.NewDecoder(in).Decode(&s)
	in.Close() // not for the program
	if err != nil {
		execFail(fmt.Errorf("read the process: %w", err))
	}
	if err := s.namespaces(); err != nil {
		execFail(err)
	}
	if err := s.apply(); err != nil {
		execFail(err)
	}
	err = unix.Exec(s.Path, s.Req.Args, s.Req.Env)
	execFail(fmt.Errorf("exec %s: %w", s.Path, err))
}

// namespaces sets up the init's namespaces, or joins them.
func (s *execSpec) namespaces() error {
	switch {
	case s.Init != nil:
		return s.Init.enter()
	case s.Join:
		return joinInit()
	}
	return nil
}

func execFail(err error) {
	fmt.Fprintf(os.Stderr, "saxvm: %v\n", err)
	os.Exit(127)
}

func (s *execSpec) apply() error {
	r := s.Req
	if err := setRlimits(r.Rlimits); err != nil {
		return err
	}
	if s.Root != "" {
		if err := unix.Chroot(s.Root); err != nil {
			return fmt.Errorf("chroot: %w", err)
		}
		if err := unix.Chdir("/"); err != nil {
			return err
		}
	}
	// as runc: with no_new_privs the filter goes on last, so it doesn't
	// see the setup; without, it must go on while still privileged
	if s.Filter != nil && !r.NoNewPrivs {
		if err := s.Filter.Install(); err != nil {
			return err
		}
	}
	if err := setCreds(r, s.LastCap); err != nil {
		return err
	}
	if r.Umask != nil {
		unix.Umask(int(*r.Umask))
	}
	if r.NoNewPrivs {
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			return fmt.Errorf("no_new_privs: %w", err)
		}
		if s.Filter != nil {
			if err := unix.Chdir(r.Cwd); err != nil {
				return fmt.Errorf("chdir %s: %w", r.Cwd, err)
			}
			return s.Filter.Install()
		}
	}
	if err := unix.Chdir(r.Cwd); err != nil {
		return fmt.Errorf("chdir %s: %w", r.Cwd, err)
	}
	return nil
}

// setCreds switches to the process's user, keeping only its capabilities.
func setCreds(r proto.Request, lastCap int) error {
	var caps capSets
	if r.Caps != nil {
		var err error
		if caps, err = parseCaps(r.Caps); err != nil {
			return err
		}
	}
	if os.Geteuid() != 0 {
		// only tests run the agent unprivileged: nothing to switch or drop
		return nil
	}
	if r.Caps != nil {
		if err := unix.Prctl(unix.PR_SET_KEEPCAPS, 1, 0, 0, 0); err != nil {
			return fmt.Errorf("keepcaps: %w", err)
		}
		for c := 0; c <= lastCap; c++ {
			if !caps.bounding.has(c) {
				if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
					return fmt.Errorf("drop %s: %w", capName(c), err)
				}
			}
		}
	}
	groups := make([]int, len(r.Groups))
	for i, g := range r.Groups {
		groups[i] = int(g)
	}
	// the syscall package changes every thread's ids
	if err := syscall.Setgroups(groups); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setresgid(int(r.GID), int(r.GID), int(r.GID)); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setresuid(int(r.UID), int(r.UID), int(r.UID)); err != nil {
		return fmt.Errorf("setuid: %w", err)
	}
	return caps.setIf(r.Caps != nil)
}

func (s capSets) setIf(ok bool) error {
	if !ok {
		return nil
	}
	return s.set()
}

type capMask [2]uint32

func (m capMask) has(c int) bool { return c < 64 && m[c/32]&(1<<(c%32)) != 0 }
func (m *capMask) add(c int)     { m[c/32] |= 1 << (c % 32) }

type capSets struct {
	bounding, effective, permitted, inheritable, ambient capMask
}

func parseCaps(c *proto.Caps) (capSets, error) {
	var s capSets
	for _, set := range []struct {
		names []string
		mask  *capMask
	}{{c.Bounding, &s.bounding}, {c.Effective, &s.effective}, {c.Permitted, &s.permitted}, {c.Inheritable, &s.inheritable}, {c.Ambient, &s.ambient}} {
		for _, n := range set.names {
			v, ok := capByName[strings.ToUpper(n)]
			if !ok {
				return s, fmt.Errorf("unknown capability %q", n)
			}
			set.mask.add(v)
		}
	}
	return s, nil
}

// set applies the effective, permitted and inheritable sets to this
// thread, then raises the ambient ones.
func (s capSets) set() error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	for i := range data {
		data[i] = unix.CapUserData{Effective: s.effective[i], Permitted: s.permitted[i], Inheritable: s.inheritable[i]}
	}
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capset: %w", err)
	}
	for c := 0; c < 64; c++ {
		if s.ambient.has(c) {
			if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_RAISE, uintptr(c), 0, 0); err != nil {
				return fmt.Errorf("ambient %s: %w", capName(c), err)
			}
		}
	}
	return nil
}

func setRlimits(ls []proto.Rlimit) error {
	for _, l := range ls {
		res, ok := rlimitByName[l.Type]
		if !ok {
			return fmt.Errorf("unknown rlimit %q", l.Type)
		}
		if err := unix.Setrlimit(res, &unix.Rlimit{Cur: l.Soft, Max: l.Hard}); err != nil {
			return fmt.Errorf("setrlimit %s: %w", l.Type, err)
		}
	}
	return nil
}

// lastCap is the highest capability this kernel knows (read it before
// the container's root is the VM's: /proc is then the container's).
func lastCap() int {
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			return n
		}
	}
	return len(capNames) - 1
}

func capName(c int) string {
	if c < len(capNames) {
		return capNames[c]
	}
	return "capability " + strconv.Itoa(c)
}

// capNames are the capabilities by number (linux/capability.h).
var capNames = []string{
	"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_DAC_READ_SEARCH", "CAP_FOWNER", "CAP_FSETID",
	"CAP_KILL", "CAP_SETGID", "CAP_SETUID", "CAP_SETPCAP", "CAP_LINUX_IMMUTABLE",
	"CAP_NET_BIND_SERVICE", "CAP_NET_BROADCAST", "CAP_NET_ADMIN", "CAP_NET_RAW", "CAP_IPC_LOCK",
	"CAP_IPC_OWNER", "CAP_SYS_MODULE", "CAP_SYS_RAWIO", "CAP_SYS_CHROOT", "CAP_SYS_PTRACE",
	"CAP_SYS_PACCT", "CAP_SYS_ADMIN", "CAP_SYS_BOOT", "CAP_SYS_NICE", "CAP_SYS_RESOURCE",
	"CAP_SYS_TIME", "CAP_SYS_TTY_CONFIG", "CAP_MKNOD", "CAP_LEASE", "CAP_AUDIT_WRITE",
	"CAP_AUDIT_CONTROL", "CAP_SETFCAP", "CAP_MAC_OVERRIDE", "CAP_MAC_ADMIN", "CAP_SYSLOG",
	"CAP_WAKE_ALARM", "CAP_BLOCK_SUSPEND", "CAP_AUDIT_READ", "CAP_PERFMON", "CAP_BPF",
	"CAP_CHECKPOINT_RESTORE",
}

var capByName = func() map[string]int {
	m := make(map[string]int, len(capNames))
	for i, n := range capNames {
		m[n] = i
	}
	return m
}()

var rlimitByName = map[string]int{
	"RLIMIT_CPU": unix.RLIMIT_CPU, "RLIMIT_FSIZE": unix.RLIMIT_FSIZE, "RLIMIT_DATA": unix.RLIMIT_DATA,
	"RLIMIT_STACK": unix.RLIMIT_STACK, "RLIMIT_CORE": unix.RLIMIT_CORE, "RLIMIT_RSS": unix.RLIMIT_RSS,
	"RLIMIT_NPROC": unix.RLIMIT_NPROC, "RLIMIT_NOFILE": unix.RLIMIT_NOFILE, "RLIMIT_MEMLOCK": unix.RLIMIT_MEMLOCK,
	"RLIMIT_AS": unix.RLIMIT_AS, "RLIMIT_LOCKS": unix.RLIMIT_LOCKS, "RLIMIT_SIGPENDING": unix.RLIMIT_SIGPENDING,
	"RLIMIT_MSGQUEUE": unix.RLIMIT_MSGQUEUE, "RLIMIT_NICE": unix.RLIMIT_NICE, "RLIMIT_RTPRIO": unix.RLIMIT_RTPRIO,
	"RLIMIT_RTTIME": unix.RLIMIT_RTTIME,
}
