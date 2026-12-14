//go:build linux

package agent

import (
	"bytes"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// As PID 1 the agent inherits every orphan in the VM. Its zombies must be
// reaped, but a blind wait would steal the exit status of the processes the
// agent itself waits for. So those are tracked from the moment they start,
// under the lock the reaper takes, and the reaper waits only for zombies it
// does not know (the design of the Mac machine's sax-init).

var (
	procMu  sync.Mutex
	tracked = map[int]*exec.Cmd{}
)

// reapInterval backs up SIGCHLD, which coalesces.
const reapInterval = 30 * time.Second

func startTracked(cmd *exec.Cmd) error {
	procMu.Lock()
	defer procMu.Unlock()
	if err := cmd.Start(); err != nil {
		return err
	}
	tracked[cmd.Process.Pid] = cmd
	return nil
}

func untrack(cmd *exec.Cmd) {
	procMu.Lock()
	defer procMu.Unlock()
	if tracked[cmd.Process.Pid] == cmd {
		delete(tracked, cmd.Process.Pid)
	}
}

func serveReaper() {
	sig := make(chan os.Signal, 16)
	signal.Notify(sig, unix.SIGCHLD)
	t := time.NewTicker(reapInterval)
	defer t.Stop()
	for {
		select {
		case <-sig:
		case <-t.C:
		}
		reapOrphans("/proc")
	}
}

func reapOrphans(procDir string) {
	procMu.Lock()
	defer procMu.Unlock()
	for _, pid := range zombieChildren(procDir, os.Getpid()) {
		if tracked[pid] != nil {
			continue
		}
		var ws unix.WaitStatus
		_, _ = unix.Wait4(pid, &ws, unix.WNOHANG, nil)
	}
}

// zombieChildren lists the zombies under procDir whose parent is ppid.
func zombieChildren(procDir string, ppid int) []int {
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(procDir, e.Name(), "stat"))
		if err != nil {
			continue
		}
		if state, parent, ok := parseStat(b); ok && state == 'Z' && parent == ppid {
			out = append(out, pid)
		}
	}
	return out
}

// parseStat reads the state and parent pid from /proc/<pid>/stat; the
// command name in parentheses may hold spaces and parentheses itself.
func parseStat(b []byte) (state byte, ppid int, ok bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, false
	}
	f := bytes.Fields(b[i+1:])
	if len(f) < 2 || len(f[0]) != 1 {
		return 0, 0, false
	}
	p, err := strconv.Atoi(string(f[1]))
	if err != nil {
		return 0, 0, false
	}
	return f[0][0], p, true
}
