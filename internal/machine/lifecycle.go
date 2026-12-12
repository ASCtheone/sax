package machine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// State is whether a machine's helper is running.
type State int

const (
	Stopped State = iota
	Running
)

func (s State) String() string {
	if s == Running {
		return "running"
	}
	return "stopped"
}

// Status is what the running helper publishes in machine.json.
type Status struct {
	PID     int               `json:"pid"`
	Started time.Time         `json:"started"`
	BootMS  int64             `json:"boot_ms"`
	CPUs    uint              `json:"cpus"`
	MemMiB  uint64            `json:"mem_mib"`
	Agent   string            `json:"agent"`
	Sockets map[string]string `json:"sockets"`
	Mounts  []string          `json:"mounts,omitempty"`
	Ports   []string          `json:"ports,omitempty"`
}

// Info describes one machine.
type Info struct {
	Name   string
	State  State
	Config Config
	Status *Status // nil when stopped
}

// Status reports a machine's state. A machine.json left by a helper that
// died is removed.
func (m *Manager) Status(name string) (Info, error) {
	if err := ValidName(name); err != nil {
		return Info{}, err
	}
	cfg, _, err := m.LoadConfig(name)
	if err != nil {
		return Info{}, err
	}
	info := Info{Name: name, Config: cfg}
	st, err := m.readStatus(name)
	if err != nil || st == nil {
		return info, err
	}
	if !processAlive(st.PID) || !helperServing(st) {
		m.cleanRunFiles(name)
		return info, nil
	}
	info.State, info.Status = Running, st
	return info, nil
}

func (m *Manager) readStatus(name string) (*Status, error) {
	b, err := os.ReadFile(filepath.Join(m.Dir(name), statusFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read machine status: %w", err)
	}
	var st Status
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parse machine status: %w", err)
	}
	return &st, nil
}

// cleanRunFiles removes what a dead helper may leave behind.
func (m *Manager) cleanRunFiles(name string) {
	for _, f := range []string{statusFile, "agent.sock", "docker.sock", "containerd.sock", "buildkitd.sock"} {
		_ = os.Remove(filepath.Join(m.Dir(name), f))
	}
}

// List returns every machine under Root, sorted by name.
func (m *Manager) List() ([]Info, error) {
	entries, err := os.ReadDir(m.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list machines: %w", err)
	}
	var out []Info
	for _, e := range entries {
		if !e.IsDir() || ValidName(e.Name()) != nil {
			continue
		}
		info, err := m.Status(e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Start boots machine name if it is not running and waits until the helper
// publishes its status. cfg is saved as the machine's config.
func (m *Manager) Start(name string, cfg Config, a Assets, timeout time.Duration) (Info, error) {
	if err := ValidName(name); err != nil {
		return Info{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Info{}, fmt.Errorf("machine %s: %w", name, err)
	}
	if info, err := m.Status(name); err != nil || info.State == Running {
		return info, err
	}
	if err := m.SaveConfig(name, cfg); err != nil {
		return Info{}, err
	}
	dir := m.Dir(name)
	logPath := filepath.Join(dir, daemonLog)
	pid, exited, err := spawnDetached(a.Helper, BuildArgs(cfg, a, dir, m.Home), logPath)
	if err != nil {
		return Info{}, fmt.Errorf("start %s: %w", helperName, err)
	}
	return m.waitRunning(name, pid, exited, logPath, timeout)
}

func (m *Manager) waitRunning(name string, pid int, exited <-chan struct{}, logPath string, timeout time.Duration) (Info, error) {
	deadline := time.After(timeout)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if st, err := m.readStatus(name); err == nil && st != nil && st.PID == pid {
			return m.Status(name)
		}
		select {
		case <-exited:
			return Info{}, fmt.Errorf("machine %s failed to start:\n%s", name, tail(logPath, 20))
		case <-deadline:
			_ = terminate(pid, true)
			afterKill(name)
			return Info{}, fmt.Errorf("machine %s did not come up in %v:\n%s", name, timeout, tail(logPath, 20))
		case <-tick.C:
		}
	}
}

// Stop asks the helper to shut the VM down (SIGTERM) and waits; after
// timeout it is killed. Stopping a stopped machine is a no-op.
func (m *Manager) Stop(name string, timeout time.Duration) error {
	info, err := m.Status(name)
	if err != nil || info.State != Running {
		return err
	}
	pid := info.Status.PID
	if err := terminate(pid, false); err != nil {
		return fmt.Errorf("stop machine %s: %w", name, err)
	}
	if !waitExit(pid, timeout) {
		_ = terminate(pid, true)
		waitExit(pid, 2*time.Second)
		afterKill(name)
	}
	m.cleanRunFiles(name)
	return nil
}

func waitExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return !processAlive(pid)
}

// Remove deletes a stopped machine, including its data disk.
func (m *Manager) Remove(name string) error {
	info, err := m.Status(name)
	if err != nil {
		return err
	}
	if info.State == Running {
		return fmt.Errorf("machine %s is running; stop it first", name)
	}
	if _, err := os.Stat(m.Dir(name)); err != nil {
		return fmt.Errorf("machine %s: %w", name, err)
	}
	if goos == "windows" {
		if err := unregisterWSL(WSLDistro(name)); err != nil {
			return fmt.Errorf("remove machine %s: %w", name, err)
		}
	}
	if err := os.RemoveAll(m.Dir(name)); err != nil {
		return fmt.Errorf("remove machine %s: %w", name, err)
	}
	return nil
}

// tail returns the last n lines of a file, for error messages.
func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "(no " + filepath.Base(path) + ")"
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
