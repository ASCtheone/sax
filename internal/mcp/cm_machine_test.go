package mcp

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/machine"
)

// fakeMachines is an in-memory machine manager.
type fakeMachines struct {
	infos    map[string]machine.Info
	saved    map[string]machine.Config
	started  []machine.Config
	stopped  []string
	startErr error
}

func (f *fakeMachines) Status(name string) (machine.Info, error) {
	if i, ok := f.infos[name]; ok {
		return i, nil
	}
	return machine.Info{Name: name, State: machine.Stopped}, nil
}

func (f *fakeMachines) List() ([]machine.Info, error) {
	var out []machine.Info
	for _, i := range f.infos {
		out = append(out, i)
	}
	return out, nil
}

func (f *fakeMachines) LoadConfig(name string) (machine.Config, bool, error) {
	c, ok := f.saved[name]
	return c, ok, nil
}

func (f *fakeMachines) Start(name string, cfg machine.Config, _ machine.Assets, _ time.Duration) (machine.Info, error) {
	if f.startErr != nil {
		return machine.Info{}, f.startErr
	}
	f.started = append(f.started, cfg)
	i := machine.Info{Name: name, State: machine.Running, Config: cfg,
		Status: &machine.Status{PID: 42, CPUs: cfg.CPUs, MemMiB: cfg.MemMiB, Sockets: map[string]string{"docker": "/m/docker.sock"}}}
	f.infos[name] = i
	return i, nil
}

func (f *fakeMachines) Stop(name string, _ time.Duration) error {
	f.stopped = append(f.stopped, name)
	delete(f.infos, name)
	return nil
}

// onMac makes the machine package act as on macOS with fake machines.
func onMac(t *testing.T) *fakeMachines {
	t.Helper()
	t.Cleanup(machine.OverrideOS("darwin"))
	f := &fakeMachines{infos: map[string]machine.Info{}, saved: map[string]machine.Config{}}
	oldNew, oldAssets := newMachineManager, findMachineAssets
	newMachineManager = func() (machineManager, error) { return f, nil }
	findMachineAssets = func(context.Context) (machine.Assets, error) { return machine.Assets{}, nil }
	t.Cleanup(func() { newMachineManager, findMachineAssets = oldNew, oldAssets })
	return f
}

func TestCMMachineMac(t *testing.T) {
	f := onMac(t)
	s, _ := newCMServer(t)
	var st machineStatus
	call(t, s, "sax_cm_machine_status", map[string]interface{}{}, &st)
	if st.Name != "default" || st.State != "stopped" || st.PID != 0 {
		t.Errorf("status of a stopped machine = %+v", st)
	}
	f.saved["dev"] = machine.Config{CPUs: 2, MemMiB: 2048, DiskGiB: 10, ShareHome: true}
	if text, isErr := call(t, s, "sax_cm_machine_start", map[string]interface{}{"machine": "dev", "cpus": 4.0, "no_home": true}, &st); isErr {
		t.Fatalf("start: %s", text)
	}
	want := machine.Config{CPUs: 4, MemMiB: 2048, DiskGiB: 10, ShareHome: false}
	if len(f.started) != 1 || f.started[0] != want {
		t.Errorf("started with %+v, want %+v", f.started, want)
	}
	if st.State != "running" || st.PID != 42 || st.Sockets["docker"] != "unix:///m/docker.sock" || st.Started == nil {
		t.Errorf("start = %+v", st)
	}
	call(t, s, "sax_cm_machine_start", map[string]interface{}{"machine": "dev"}, &st)
	if len(f.started) != 1 || st.State != "running" {
		t.Errorf("second start started again: %d", len(f.started))
	}
	var list []machineStatus
	call(t, s, "sax_cm_machine_list", map[string]interface{}{}, &list)
	if len(list) != 1 || list[0].Name != "dev" {
		t.Errorf("list = %+v", list)
	}
	call(t, s, "sax_cm_machine_stop", map[string]interface{}{"machine": "dev"}, &st)
	if st.State != "stopped" || f.stopped[0] != "dev" {
		t.Errorf("stop = %+v", st)
	}
}

func TestCMMachineStartErrors(t *testing.T) {
	f := onMac(t)
	s, _ := newCMServer(t)
	cases := []struct {
		args map[string]interface{}
		want string
	}{
		{map[string]interface{}{"machine": "Bad Name!"}, "machine"},
		{map[string]interface{}{"mem": 10.0}, "memory"},
	}
	for _, c := range cases {
		if text, isErr := call(t, s, "sax_cm_machine_start", c.args, nil); !isErr || !strings.Contains(text, c.want) {
			t.Errorf("start %v = %q", c.args, text)
		}
	}
	f.startErr = errors.New("no assets")
	if text, isErr := call(t, s, "sax_cm_machine_start", map[string]interface{}{}, nil); !isErr || !strings.Contains(text, "no assets") {
		t.Errorf("start failure = %q", text)
	}
}

func TestCMMachineLinux(t *testing.T) {
	t.Cleanup(machine.OverrideOS("linux"))
	dir := t.TempDir()
	t.Setenv("SAX_ENGINE_SOCK", filepath.Join(dir, "engine.sock"))
	t.Setenv("SAX_BUILDKIT_SOCK", filepath.Join(dir, "buildkit.sock"))
	s, _ := newCMServer(t)
	var st machineStatus
	call(t, s, "sax_cm_machine_status", map[string]interface{}{}, &st)
	if !st.Native || st.State != "stopped" || !strings.Contains(st.Error, "sax-engine") {
		t.Errorf("status without an engine = %+v", st)
	}
	l, err := net.Listen("unix", filepath.Join(dir, "engine.sock"))
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	defer l.Close()
	call(t, s, "sax_cm_machine_status", map[string]interface{}{}, &st)
	if st.State != "running" || !strings.Contains(st.Error, "sax-buildkitd") {
		t.Errorf("status with an engine = %+v", st)
	}
	var list []machineStatus
	call(t, s, "sax_cm_machine_list", map[string]interface{}{}, &list)
	if len(list) != 1 || !list[0].Native {
		t.Errorf("list = %+v", list)
	}
	for _, tool := range []string{"sax_cm_machine_start", "sax_cm_machine_stop"} {
		if text, isErr := call(t, s, tool, map[string]interface{}{}, nil); !isErr || !strings.Contains(text, "systemctl") {
			t.Errorf("%s on Linux = %q", tool, text)
		}
	}
	if text, isErr := call(t, s, "sax_cm_machine_status", map[string]interface{}{"machine": "dev"}, nil); !isErr || !strings.Contains(text, "no machine") {
		t.Errorf("other machine on Linux = %q", text)
	}
}

func TestConnectEngineReal(t *testing.T) {
	t.Run("linux", func(t *testing.T) {
		t.Cleanup(machine.OverrideOS("linux"))
		dir := t.TempDir()
		sock := filepath.Join(dir, "engine.sock")
		t.Setenv("SAX_ENGINE_SOCK", sock)
		t.Setenv("SAX_BUILDKIT_SOCK", filepath.Join(dir, "bk.sock"))
		if _, err := connectEngineReal("default"); err == nil || !strings.Contains(err.Error(), "not running") {
			t.Errorf("no engine: %v", err)
		}
		if _, err := connectEngineReal("dev"); err == nil || !strings.Contains(err.Error(), "no machine") {
			t.Errorf("other machine: %v", err)
		}
		if _, err := buildkitAddr("default"); err == nil {
			t.Error("buildkit without a socket")
		}
		if _, err := buildkitAddr("dev"); err == nil {
			t.Error("buildkit of another machine")
		}
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Skipf("unix socket: %v", err)
		}
		defer l.Close()
		e, err := connectEngineReal("default")
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		e.Close()
	})
	t.Run("mac", func(t *testing.T) {
		t.Cleanup(machine.OverrideOS("darwin"))
		t.Setenv("HOME", t.TempDir())
		if _, err := connectEngineReal("default"); err == nil || !strings.Contains(err.Error(), "not running") {
			t.Errorf("stopped machine: %v", err)
		}
		if _, err := buildkitAddr("default"); err == nil || !strings.Contains(err.Error(), "not running") {
			t.Errorf("buildkit of a stopped machine: %v", err)
		}
	})
}

func TestCMMBuilderNoMachine(t *testing.T) {
	t.Cleanup(machine.OverrideOS("darwin"))
	t.Setenv("HOME", t.TempDir())
	if err := cmmBuilder("default", os.Stderr)(t.Context(), []string{"."}); err == nil {
		t.Error("build without a machine succeeded")
	}
}
