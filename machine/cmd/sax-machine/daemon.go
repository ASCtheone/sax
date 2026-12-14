//go:build darwin

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Code-Hex/vz/v4"
)

const (
	statusFile = "machine.json" // present while the daemon runs
	agentSock  = "agent.sock"   // raw relay to sax-init's exec service
)

// status is what a running daemon publishes in <state>/machine.json.
type status struct {
	PID     int               `json:"pid"`
	Started time.Time         `json:"started"`
	BootMS  int64             `json:"boot_ms"`
	CPUs    uint              `json:"cpus"`
	MemMiB  uint64            `json:"mem_mib"`
	Agent   string            `json:"agent"`
	Sockets map[string]string `json:"sockets"` // name -> host unix socket
	Mounts  []string          `json:"mounts,omitempty"`
	Ports   []string          `json:"ports,omitempty"`
}

// writeStatus replaces <dir>/machine.json atomically (temp file + rename).
func writeStatus(dir string, st status) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode status: %w", err)
	}
	tmp, err := os.CreateTemp(dir, statusFile+".*")
	if err != nil {
		return fmt.Errorf("create status: %w", err)
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("write status: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close status: %w", err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, statusFile)); err != nil {
		return fmt.Errorf("publish status: %w", err)
	}
	return nil
}

func removeStatus(dir string) { _ = os.Remove(filepath.Join(dir, statusFile)) }

// serveAgent relays every connection on ln to a fresh exec stream, until ln
// is closed. The bytes are the proto frames of one guest process.
func serveAgent(ln net.Listener, dial execDialer, logger *log.Logger) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				logger.Printf("agent: accept: %v", err)
			}
			return
		}
		go func() {
			defer c.Close()
			g, err := dial()
			if err != nil {
				logger.Printf("agent: dial guest: %v", err)
				return
			}
			defer g.Close()
			splice(c, g)
		}()
	}
}

// runDaemon publishes the agent socket and status, then waits for SIGTERM,
// SIGINT or SIGHUP, or for the guest to power off. The caller shuts down.
func runDaemon(o options, m *machine) int {
	logger, err := hostLogger(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, err)
		return 1
	}
	agentPath := filepath.Join(o.state, agentSock)
	if err := removeStaleSocket(agentPath); err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, err)
		return 1
	}
	ln, err := net.Listen("unix", agentPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, "listen agent:", err)
		return 1
	}
	defer ln.Close()
	if err := os.Chmod(agentPath, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, "chmod agent:", err)
		return 1
	}
	go serveAgent(ln, m.dialExec, logger)
	if o.cm || o.docker {
		stop := make(chan struct{})
		defer close(stop)
		go keepClock(guestRunner(m), logger, stop)
	}

	if err := writeStatus(o.state, newStatus(o, m, agentPath)); err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, err)
		return 1
	}
	defer removeStatus(o.state)
	logger.Printf("daemon up (pid %d, boot %v)", os.Getpid(), m.bootTime.Round(time.Millisecond))
	reason := waitForStop(m)
	logger.Printf("daemon stopping: %s", reason)
	return 0
}

func newStatus(o options, m *machine, agentPath string) status {
	st := status{
		PID: os.Getpid(), Started: time.Now().UTC(), BootMS: m.bootTime.Milliseconds(),
		CPUs: o.cpus, MemMiB: o.memMiB, Agent: agentPath, Sockets: map[string]string{},
	}
	for _, s := range o.socks {
		st.Sockets[sockName(s.HostPath)] = s.HostPath
	}
	for _, mt := range o.mounts {
		st.Mounts = append(st.Mounts, mt.Host+":"+mt.Guest)
	}
	for _, p := range o.ports {
		st.Ports = append(st.Ports, p.String())
	}
	return st
}

// sockName is the socket file name without ".sock" (containerd, buildkitd).
func sockName(p string) string {
	b := filepath.Base(p)
	return b[:len(b)-len(filepath.Ext(b))]
}

func waitForStop(m *machine) string {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sig)
	states := make(chan vz.VirtualMachineState, 4)
	stop, err := m.vm.StateChangedNotify(states)
	if err == nil {
		defer stop()
	}
	for {
		select {
		case s := <-sig:
			return "signal " + s.String()
		case st := <-states:
			if st == vz.VirtualMachineStateStopped || st == vz.VirtualMachineStateError {
				return fmt.Sprintf("guest state %v", st)
			}
		}
	}
}
