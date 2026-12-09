// Package machine manages sax container machines: Linux VMs that run the
// container engine (containerd, BuildKit) on hosts without a Linux kernel.
// The VM itself is run by the separate, signed sax-machine helper; this
// package keeps per-machine state in <root>/<name>/, starts the helper as a
// detached daemon and talks to it through files and signals only.
package machine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
)

const (
	// DefaultName is the machine used when none is given.
	DefaultName = "default"

	configFile = "config.json"  // Config, written by sax
	statusFile = "machine.json" // Status, written by the running helper
	daemonLog  = "daemon.log"   // helper stdout/stderr
	dataDisk   = "data.img"     // persistent ext4 disk (images, volumes, cache)
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidName reports whether name can be used as a machine name (it becomes
// a directory name).
func ValidName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("bad machine name %q: use 1-32 of a-z, 0-9 and -, starting with a letter or digit", name)
	}
	return nil
}

// Config is a machine's persistent settings.
type Config struct {
	CPUs      uint   `json:"cpus"`
	MemMiB    uint64 `json:"mem_mib"`
	DiskGiB   int64  `json:"disk_gib"`
	ShareHome bool   `json:"share_home"` // $HOME at the same path in the guest
}

// DefaultConfig is half the host's CPUs (2 to 4), 4 GiB of memory, a 64 GiB
// sparse data disk, and $HOME shared.
func DefaultConfig() Config {
	cpus := uint(runtime.NumCPU() / 2)
	cpus = max(2, min(cpus, 4))
	return Config{CPUs: cpus, MemMiB: 4096, DiskGiB: 64, ShareHome: true}
}

// Validate rejects settings the VM cannot boot with.
func (c Config) Validate() error {
	switch {
	case c.CPUs < 1:
		return errors.New("cpus must be at least 1")
	case c.MemMiB < 1024:
		return errors.New("memory must be at least 1024 MiB")
	case c.DiskGiB < 1:
		return errors.New("disk must be at least 1 GiB")
	}
	return nil
}

// Manager owns the machines under Root.
type Manager struct {
	Root string // e.g. ~/.sax/machines
	Home string // shared into the guest when Config.ShareHome
}

// NewManager uses ~/.sax/machines and the user's home directory.
func NewManager() (*Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("home directory: %w", err)
	}
	return &Manager{Root: filepath.Join(home, ".sax", "machines"), Home: home}, nil
}

// Dir is the state directory of machine name.
func (m *Manager) Dir(name string) string { return filepath.Join(m.Root, name) }

// LoadConfig returns the machine's config; ok is false if it has none yet.
func (m *Manager) LoadConfig(name string) (Config, bool, error) {
	b, err := os.ReadFile(filepath.Join(m.Dir(name), configFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, fmt.Errorf("read machine config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, false, fmt.Errorf("parse %s: %w", filepath.Join(m.Dir(name), configFile), err)
	}
	return c, true, nil
}

// SaveConfig writes the machine's config, creating its directory.
func (m *Manager) SaveConfig(name string, c Config) error {
	dir := m.Dir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create machine dir: %w", err)
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encode machine config: %w", err)
	}
	return writeFileAtomic(filepath.Join(dir, configFile), append(b, '\n'))
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
