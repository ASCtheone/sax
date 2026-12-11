package main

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

// As PID 1, sax-init inherits every orphan: containerd shims and whatever
// a container's runtime double-forks. Their zombies must be reaped, but a
// blind wait would steal the exit status of commands sax-init itself waits
// for (exec.Cmd.Wait would fail with ECHILD). So its own children are
// tracked from the moment they start, under the same lock the reaper takes,
// and the reaper waits only for zombie children it does not know.

var (
	procMu  sync.Mutex
	tracked = map[int]*exec.Cmd{}
)

// reapInterval backs up SIGCHLD, which coalesces.
const reapInterval = 30 * time.Second

// startTracked starts cmd with start (cmd.Start, pty.Start...) and keeps
// the reaper off it; call untrack after cmd.Wait.
func startTracked(cmd *exec.Cmd, start func() error) error {
	procMu.Lock()
	defer procMu.Unlock()
	if err := start(); err != nil {
		return err
	}
	tracked[cmd.Process.Pid] = cmd
	return nil
}

func untrack(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	procMu.Lock()
	defer procMu.Unlock()
	// Wait freed the pid: a newer child may hold it already
	if tracked[cmd.Process.Pid] == cmd {
		delete(tracked, cmd.Process.Pid)
	}
}

// serveReaper reaps orphaned zombies on SIGCHLD and every reapInterval.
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
		reapOrphans()
	}
}

func reapOrphans() {
	procMu.Lock()
	defer procMu.Unlock()
	for _, pid := range zombieChildren("/proc", os.Getpid()) {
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

// parseStat reads the state and parent PID from /proc/<pid>/stat; the
// command name in parentheses may itself hold spaces and parentheses.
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
