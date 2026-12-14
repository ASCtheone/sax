package vmm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigFromSelfDir(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"cloud-hypervisor", "virtiofsd", "vmlinux", "saxvm-agent"} {
		touch(t, filepath.Join(dir, n))
	}
	c, err := LoadConfig(filepath.Join(dir, "none.json"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kernel != filepath.Join(dir, "vmlinux") || c.CPUs != defaultCPUs || c.MemoryMiB != defaultMemoryMiB {
		t.Fatalf("%+v", c)
	}
}

// The shim in PREFIX/bin finds the parts in PREFIX/libexec/sax (the
// tarball installs in /usr/local).
func TestLoadConfigFromPrefix(t *testing.T) {
	prefix := t.TempDir()
	parts := filepath.Join(prefix, "libexec", "sax")
	for _, n := range []string{"cloud-hypervisor", "virtiofsd", "vmlinux", "saxvm-agent"} {
		touch(t, filepath.Join(parts, n))
	}
	c, err := LoadConfig(filepath.Join(prefix, "none.json"), filepath.Join(prefix, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Kernel != filepath.Join(parts, "vmlinux") || c.Agent != filepath.Join(parts, "saxvm-agent") {
		t.Fatalf("%+v", c)
	}
}

func TestLoadConfigFile(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"clh", "vfsd", "k", "a"} {
		touch(t, filepath.Join(dir, n))
	}
	cfg := filepath.Join(dir, "saxvm.json")
	body := `{"cloud_hypervisor":"` + dir + `/clh","virtiofsd":"` + dir + `/vfsd","kernel":"` + dir + `/k","agent":"` + dir + `/a","cpus":4,"memory_mib":512}`
	touch(t, cfg)
	_ = os.WriteFile(cfg, []byte(body), 0o644)
	c, err := LoadConfig(cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if c.CloudHypervisor != dir+"/clh" || c.CPUs != 4 || c.MemoryMiB != 512 {
		t.Fatalf("%+v", c)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "saxvm.json")
	_ = os.WriteFile(cfg, []byte("{"), 0o644)
	if _, err := LoadConfig(cfg, dir); err == nil {
		t.Fatal("bad json accepted")
	}
	_ = os.WriteFile(cfg, []byte(`{"kernel":"`+dir+`/missing"}`), 0o644)
	for _, n := range []string{"cloud-hypervisor", "virtiofsd", "saxvm-agent"} {
		touch(t, filepath.Join(dir, n))
	}
	if _, err := LoadConfig(cfg, dir); err == nil {
		t.Fatal("missing kernel accepted")
	}
	_ = os.Remove(cfg)
	_ = os.Remove(filepath.Join(dir, "saxvm-agent"))
	t.Setenv("PATH", "")
	saved := assetDirs
	assetDirs = nil
	defer func() { assetDirs = saved }()
	if _, err := LoadConfig(cfg, dir); err == nil || !strings.Contains(err.Error(), "vmlinux") {
		t.Fatalf("want vmlinux not found, got %v", err)
	}
}

func TestHostMemory(t *testing.T) {
	defer func(p string) { meminfo = p }(meminfo)
	meminfo = filepath.Join(t.TempDir(), "meminfo")
	if hostMemoryMiB() != 0 {
		t.Fatal("missing meminfo")
	}
	_ = os.WriteFile(meminfo, []byte("MemFree: 1 kB\nMemTotal:       16384000 kB\n"), 0o600)
	if got := hostMemoryMiB(); got != 16000 {
		t.Fatal(got)
	}
}

// On arm64 a VM can't hot-add CPUs: its maximum is the CPUs it boots with.
func TestLoadConfigNoCPUHotplug(t *testing.T) {
	defer func(v bool) { cpuHotplug = v }(cpuHotplug)
	dir := t.TempDir()
	for _, n := range []string{"cloud-hypervisor", "virtiofsd", "vmlinux", "saxvm-agent"} {
		touch(t, filepath.Join(dir, n))
	}
	cpuHotplug = false
	c, err := LoadConfig(filepath.Join(dir, "none.json"), dir)
	if err != nil || !c.NoCPUHotplug {
		t.Fatalf("%+v %v", c, err)
	}
	if got := cpusArg(c); got != "boot=2,max=2" {
		t.Errorf("--cpus %s", got)
	}
	c.NoCPUHotplug, c.MaxCPUs = false, 8
	if got := cpusArg(c); got != "boot=2,max=8" {
		t.Errorf("--cpus %s", got)
	}
}
