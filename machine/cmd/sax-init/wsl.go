//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// wslMain runs the container machine in a WSL 2 distro: WSL's init has
// mounted /proc, /sys, cgroup2 and /run, and set up the network, so only
// emulation and the daemons are left. It stays in the foreground: the
// distro lives while it runs (the Windows side keeps wsl.exe open), and
// stopping it (SIGTERM, or wsl.exe closing) stops the daemons.
func wslMain() int {
	wslMode = true
	_ = os.Setenv("PATH", guestPath)
	logf("sax-init wsl starting (pid %d)", os.Getpid())
	if err := os.MkdirAll("/run/sax", 0o755); err != nil {
		logf("mkdir /run/sax: %v", err)
		return 1
	}
	if err := setupEmulation(); err != nil {
		logf("emulation (continuing): %v", err)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	if err := startCM(); err != nil {
		logf("cm: %v", err)
		stopTracked()
		return 1
	}
	fmt.Println("ready") // the Windows side waits for this line
	s := <-sig
	logf("%v: stopping", s)
	stopTracked()
	return 0
}

// stopTracked sends SIGTERM to the daemons sax-init started (the engine
// first, containerd last) and gives them stopGrace to exit.
func stopTracked() {
	procMu.Lock()
	cmds := make([]*os.Process, 0, len(tracked))
	for _, c := range tracked {
		cmds = append(cmds, c.Process)
	}
	procMu.Unlock()
	for _, p := range cmds {
		_ = p.Signal(syscall.SIGTERM)
	}
	deadline := time.Now().Add(stopGrace)
	for _, p := range cmds {
		for time.Now().Before(deadline) && p.Signal(syscall.Signal(0)) == nil {
			time.Sleep(100 * time.Millisecond)
		}
		_ = p.Kill()
	}
}

const stopGrace = 20 * time.Second

// dialMain relays stdin and stdout to the Unix socket in args: the
// Windows side runs it through wsl.exe for each named-pipe connection.
func dialMain(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: sax-init dial SOCKET")
		return 2
	}
	conn, err := net.DialTimeout("unix", args[0], 10*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax-init dial:", err)
		return 1
	}
	if err := relay(conn.(*net.UnixConn), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "sax-init dial:", err)
		return 1
	}
	return 0
}

// relay copies in to conn and conn to out until conn's side ends; the end
// of in half-closes conn, so a request's reader sees EOF and can answer.
func relay(conn *net.UnixConn, in io.Reader, out io.Writer) error {
	defer conn.Close()
	sent := make(chan error, 1)
	go func() {
		_, err := io.Copy(conn, in)
		_ = conn.CloseWrite()
		sent <- err
	}()
	_, err := io.Copy(out, conn)
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	return err
}
