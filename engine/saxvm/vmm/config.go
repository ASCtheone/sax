package vmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// ConfigPath is where an administrator overrides the VM assets and size.
const ConfigPath = "/etc/sax/saxvm.json"

// Config locates the VM's parts and sizes it.
type Config struct {
	CloudHypervisor string `json:"cloud_hypervisor"`
	Virtiofsd       string `json:"virtiofsd"`
	Kernel          string `json:"kernel"`
	Agent           string `json:"agent"`
	CPUs            int    `json:"cpus,omitempty"`
	MemoryMiB       int    `json:"memory_mib,omitempty"`
}

const (
	defaultCPUs      = 2
	defaultMemoryMiB = 1024
)

// assetDirs are searched, after the shim's own directory, for assets the
// config leaves out.
var assetDirs = []string{"/opt/sax/vm", "/usr/libexec/sax"}

// LoadConfig reads path (missing is fine) and fills what it leaves out from
// selfDir, the asset directories and PATH. It fails if a part is missing.
func LoadConfig(path, selfDir string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &c); err != nil {
			return Config{}, fmt.Errorf("%s: %w", path, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return Config{}, err
	}
	dirs := append([]string{selfDir}, assetDirs...)
	for _, f := range []struct {
		dst  *string
		name string
		path bool
	}{
		{&c.CloudHypervisor, "cloud-hypervisor", true},
		{&c.Virtiofsd, "virtiofsd", true},
		{&c.Kernel, "vmlinux", false},
		{&c.Agent, "saxvm-agent", false},
	} {
		if *f.dst == "" {
			*f.dst = find(dirs, f.name, f.path)
		}
		if *f.dst == "" {
			return Config{}, fmt.Errorf("saxvm: %s not found (set it in %s)", f.name, path)
		}
		if _, err := os.Stat(*f.dst); err != nil {
			return Config{}, fmt.Errorf("saxvm: %w", err)
		}
	}
	if c.CPUs <= 0 {
		c.CPUs = defaultCPUs
	}
	if c.MemoryMiB <= 0 {
		c.MemoryMiB = defaultMemoryMiB
	}
	return c, nil
}

func find(dirs []string, name string, onPath bool) string {
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if onPath {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}
