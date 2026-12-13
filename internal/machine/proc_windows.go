//go:build windows

package machine

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

var errUnsupported = errors.New("not supported on Windows")

const (
	createBreakawayFromJob = 0x01000000
	stillActive            = 259
)

// spawnDetached starts path in its own process group, without a console,
// so it outlives sax; outside the job of an ssh session or a terminal
// that kills its processes on exit, when the job allows it.
func spawnDetached(path string, args []string, logPath string) (int, <-chan struct{}, error) {
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, nil, fmt.Errorf("open %s: %w", logPath, err)
	}
	defer logf.Close()
	start := func(flags uint32) (*exec.Cmd, error) {
		cmd := exec.Command(path, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, logf, logf
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW | flags,
		}
		return cmd, cmd.Start()
	}
	cmd, err := start(createBreakawayFromJob)
	if err != nil { // the job does not allow breaking away
		if cmd, err = start(0); err != nil {
			return 0, nil, err
		}
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	return cmd.Process.Pid, exited, nil
}

// processAlive reports whether pid is a running process.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED) // someone else's
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

// stopEventName is the event a machine helper (pid) waits on to stop: the
// Windows stand-in for SIGTERM.
func stopEventName(pid int) string { return `Local\sax-machine-stop-` + strconv.Itoa(pid) }

// terminate asks the helper to stop (its stop event), or kills it.
func terminate(pid int, kill bool) error {
	if !kill {
		name, err := windows.UTF16PtrFromString(stopEventName(pid))
		if err != nil {
			return err
		}
		h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
		if err == nil {
			defer windows.CloseHandle(h)
			return windows.SetEvent(h)
		}
		if !processAlive(pid) {
			return nil
		}
		// not a helper that listens (or not yet): kill it
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) { // gone
			return nil
		}
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}
