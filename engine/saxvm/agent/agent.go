//go:build linux

// Package agent is PID 1 of a saxvm VM. It mounts the basics and the host's
// shared directory, opens the control channel to the host, prepares the
// container's root on the host's Setup, and runs one process per vsock
// connection.
package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/asc/sax/engine/saxvm/seccomp"
	"golang.org/x/sys/unix"
)

const shareDir = "/run/sax"

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "saxvm-agent: "+format+"\n", args...)
}

// Main runs the agent; it never returns.
func Main() {
	if IsExec() {
		ExecMain()
	}
	if err := boot(); err != nil {
		logf("%v", err)
		powerOff()
	}
	select {}
}

var baseMounts = []struct{ src, dst, typ string }{
	{"proc", "/proc", "proc"},
	{"sysfs", "/sys", "sysfs"},
	{"devtmpfs", "/dev", "devtmpfs"},
	{"tmpfs", "/run", "tmpfs"},
}

func boot() error {
	for _, m := range baseMounts {
		_ = os.MkdirAll(m.dst, 0o755)
		if err := unix.Mount(m.src, m.dst, m.typ, unix.MS_NOSUID, ""); err != nil && err != unix.EBUSY {
			return fmt.Errorf("mount %s: %w", m.dst, err)
		}
	}
	if err := os.MkdirAll(shareDir, 0o755); err != nil {
		return err
	}
	if err := unix.Mount(proto.ShareTag, shareDir, "virtiofs", 0, ""); err != nil {
		return fmt.Errorf("mount the shared directory: %w", err)
	}
	go serveReaper()
	l, err := vsockListen(proto.ProcessPort)
	if err != nil {
		return err
	}
	ctl, err := vsockDial(proto.HelloPort)
	if err != nil {
		return err
	}
	a := &agent{root: filepath.Join(shareDir, proto.RootfsDir), share: shareDir, cgroups: cgroupRoot}
	go a.serveProcesses(l)
	a.control(ctl)
	return nil
}

type agent struct {
	root     string
	share    string // the shared directory
	cgroups  string // where a pod VM's members get their cgroups
	filter   *seccomp.Filter
	lastCap  int
	mu       sync.Mutex
	ready    bool
	initSeen bool
	// pod: other containers join this VM (members, by ID)
	pod     bool
	members map[string]*member
}

// control serves the host's control channel; when it ends the VM ends.
func (a *agent) control(ctl io.ReadWriter) {
	defer powerOff()
	var wmu sync.Mutex
	send := func(typ byte, b []byte) {
		wmu.Lock()
		defer wmu.Unlock()
		_ = proto.WriteFrame(ctl, typ, b)
	}
	stop := make(chan struct{})
	defer close(stop)
	var watching bool
	for {
		typ, b, err := proto.ReadFrame(ctl)
		if err != nil {
			return
		}
		switch typ {
		case proto.TypeSetup:
			if err := a.setup(b); err != nil {
				logf("setup: %v", err)
				send(proto.TypeError, []byte(err.Error()))
				if errors.As(err, new(fatal)) {
					return
				}
				continue
			}
			send(proto.TypeOK, nil)
			if !watching {
				watching = true
				go watchOOM(vmstat, oomInterval, func(n int64) { send(proto.TypeOOM, codeBytes(int32(min(n, 1<<31-1)))) }, stop)
			}
		case proto.TypeAdd, proto.TypeRemove:
			reply(send, a.member(typ, b))
		case proto.TypeOnline:
			go onlineFor(onlineWindow, 50*time.Millisecond)
		case proto.TypePowerOff:
			return
		}
	}
}

func (a *agent) setup(b []byte) error {
	var s proto.Setup
	if err := proto.DecodeJSON(b, &s); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ready {
		return fmt.Errorf("the container is already set up")
	}
	if err := setupRoot(shareDir, a.root, s); err != nil {
		return err
	}
	if err := setupNet(s.Net); err != nil {
		return err
	}
	if s.Seccomp != nil {
		f, err := seccomp.Compile(s.Seccomp, seccomp.Native)
		if err != nil {
			return err
		}
		a.filter = f
	}
	if err := maskPaths(a.root, s.Masked, "/dev/null"); err != nil {
		return err
	}
	if err := readonlyPaths(a.root, s.ReadonlyPaths); err != nil {
		return err
	}
	a.lastCap = lastCap() // the VM's /proc, before the switch
	if s.Pod {
		// the share stays: members join with their roots there
		if err := mountCgroups(a.cgroups); err != nil {
			return err
		}
		a.pod, a.ready = true, true
		return nil
	}
	sys, err := switchRoot(a.root)
	if err != nil {
		return fatal{err}
	}
	if err := checkProc(); err != nil {
		return fatal{err}
	}
	a.root = ""
	setSysDir(sys)
	a.ready = true
	return nil
}

func (a *agent) serveProcesses(l vsockListener) {
	for {
		c, err := l.accept()
		if err != nil {
			logf("accept: %v", err)
			return
		}
		go a.serveProcess(c)
	}
}

func (a *agent) serveProcess(c *os.File) {
	defer c.Close()
	p := &process{conn: c}
	typ, b, err := proto.ReadFrame(c)
	if err != nil || typ != proto.TypeRequest {
		return
	}
	var req proto.Request
	if err := proto.DecodeJSON(b, &req); err != nil {
		p.fail(err)
		return
	}
	ad, err := a.admit(req.Container, req.ID)
	if err != nil {
		p.fail(err)
		return
	}
	p.root, p.filter, p.lastCap, p.cgroup = ad.root, ad.filter, ad.lastCap, ad.cgroup
	p.init = req.ID == "init"
	p.run(req)
}

// member adds or removes a pod member.
func (a *agent) member(typ byte, b []byte) error {
	if typ == proto.TypeAdd {
		return a.addMember(b)
	}
	return a.removeMember(b)
}

// reply answers a control request.
func reply(send func(byte, []byte), err error) {
	if err != nil {
		logf("%v", err)
		send(proto.TypeError, []byte(err.Error()))
		return
	}
	send(proto.TypeOK, nil)
}

// fatal is a setup error the VM can't recover from (a half-switched
// root): the agent reports it and powers off.
type fatal struct{ error }

func (f fatal) Unwrap() error { return f.error }

func powerOff() {
	unix.Sync()
	_ = unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF)
	select {}
}
