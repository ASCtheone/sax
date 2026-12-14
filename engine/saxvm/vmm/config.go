package vmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
	// what `docker update` can grow a running VM to (CPU and memory
	// hotplug); default: the host's CPUs and memory
	MaxCPUs      int `json:"max_cpus,omitempty"`
	MaxMemoryMiB int `json:"max_memory_mib,omitempty"`
	// NoCPUHotplug: a VM keeps the CPUs it boots with (arm64: Cloud
	// Hypervisor boots the guest with a device tree, no ACPI, and hot-adds
	// CPUs only through ACPI); memory still grows (virtio-mem)
	NoCPUHotplug bool `json:"-"`
}

const (
	defaultCPUs      = 2
	defaultMemoryMiB = 1024
)

// assetDirs are searched, after the shim's own directory and
// ../libexec/sax next to it (a tarball's prefix), for assets the config
// leaves out.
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
	dirs := append([]string{selfDir, filepath.Join(selfDir, "..", "libexec", "sax")}, assetDirs...)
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
	if c.MaxCPUs <= 0 {
		c.MaxCPUs = runtime.NumCPU()
	}
	c.NoCPUHotplug = !cpuHotplug
	if c.MaxMemoryMiB <= 0 {
		c.MaxMemoryMiB = hostMemoryMiB()
	}
	return c, nil
}

// cpuHotplug says whether the VM can hot-add CPUs on this architecture.
var cpuHotplug = runtime.GOARCH != "arm64"

// cpusArg is Cloud Hypervisor's --cpus: the CPUs c boots with, and as many
// as it may grow to.
func cpusArg(c Config) string {
	maxCPUs := max(c.MaxCPUs, c.CPUs)
	if c.NoCPUHotplug {
		maxCPUs = c.CPUs
	}
	return fmt.Sprintf("boot=%d,max=%d", c.CPUs, maxCPUs)
}

// hostMemoryMiB is the host's memory (MemTotal), or 0 if unknown.
func hostMemoryMiB() int {
	b, err := os.ReadFile(meminfo)
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "MemTotal:"); ok {
			f := strings.Fields(v)
			if len(f) > 0 {
				kb, _ := strconv.Atoi(f[0])
				return kb >> 10
			}
		}
	}
	return 0
}

var meminfo = "/proc/meminfo"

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
