package machine

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestValidName(t *testing.T) {
	for _, ok := range []string{"default", "a", "dev-2", "x1234567890123456789012345678901"} {
		if err := ValidName(ok); err != nil {
			t.Errorf("ValidName(%q) = %v, want ok", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "A", "a_b", "a/b", "..", "a b", "x12345678901234567890123456789012"} {
		if err := ValidName(bad); err == nil {
			t.Errorf("ValidName(%q) = nil, want error", bad)
		}
	}
}

func TestConfigRoundTripAndDefaults(t *testing.T) {
	m := &Manager{Root: t.TempDir()}
	if _, ok, err := m.LoadConfig("default"); err != nil || ok {
		t.Fatalf("LoadConfig on new machine = ok %v err %v, want missing", ok, err)
	}
	cfg := Config{CPUs: 3, MemMiB: 3072, DiskGiB: 20, ShareHome: true}
	if err := m.SaveConfig("default", cfg); err != nil {
		t.Fatal(err)
	}
	got, ok, err := m.LoadConfig("default")
	if err != nil || !ok || got != cfg {
		t.Fatalf("LoadConfig = %+v %v %v, want %+v", got, ok, err, cfg)
	}
	fi, err := os.Stat(filepath.Join(m.Dir("default"), configFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config file mode = %v, %v", fi.Mode().Perm(), err)
	}
}

func TestConfigValidate(t *testing.T) {
	good := DefaultConfig()
	if err := good.Validate(); err != nil {
		t.Fatalf("default config invalid: %v", err)
	}
	bad := []Config{
		{CPUs: 0, MemMiB: 2048, DiskGiB: 64},
		{CPUs: 2, MemMiB: 256, DiskGiB: 64},
		{CPUs: 2, MemMiB: 2048, DiskGiB: 0},
	}
	for _, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("Validate(%+v) = nil, want error", c)
		}
	}
}

func TestBuildArgs(t *testing.T) {
	a := Assets{Helper: "/h", Kernel: "/k", Initrd: "/i", Image: "/r.erofs"}
	cfg := Config{CPUs: 4, MemMiB: 4096, DiskGiB: 64, ShareHome: true}
	got := BuildArgs(cfg, a, "/state/default", "/Users/me")
	want := []string{
		"-cm", "-daemon", "-state", "/state/default",
		"-kernel", "/k", "-initrd", "/i", "-image", "/r.erofs",
		"-data", "/state/default/data.img", "-data-size", "64",
		"-cpus", "4", "-mem", "4096",
		"-ws", "/Users/me",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildArgs =\n %v\nwant\n %v", got, want)
	}
	cfg.ShareHome = false
	if got := BuildArgs(cfg, a, "/s", "/Users/me"); got[len(got)-2] == "-ws" {
		t.Fatalf("home shared with ShareHome=false: %v", got)
	}
}
