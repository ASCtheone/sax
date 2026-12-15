package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/asc/sax/internal/machine"
)

// machineManager is the part of *machine.Manager the machine tools use.
type machineManager interface {
	Status(name string) (machine.Info, error)
	List() ([]machine.Info, error)
	LoadConfig(name string) (machine.Config, bool, error)
	Start(name string, cfg machine.Config, a machine.Assets, timeout time.Duration) (machine.Info, error)
	Stop(name string, timeout time.Duration) error
}

// Tests replace these so they never start a VM.
var (
	newMachineManager = func() (machineManager, error) { return machine.NewManager() }
	findMachineAssets = func(ctx context.Context) (machine.Assets, error) {
		if err := machine.EnsureGuest(ctx, os.Getenv, io.Discard); err != nil {
			return machine.Assets{}, err
		}
		exe, _ := os.Executable()
		return machine.FindAssets(os.Getenv, exe)
	}
)

// machineStatus is a machine's state as the machine tools report it.
type machineStatus struct {
	Name    string            `json:"name"`
	State   string            `json:"state"`
	Native  bool              `json:"native,omitempty"` // the engine on this Linux host, not a VM
	PID     int               `json:"pid,omitempty"`
	Started *time.Time        `json:"started,omitempty"`
	BootMS  int64             `json:"boot_ms,omitempty"`
	CPUs    uint              `json:"cpus,omitempty"`
	MemMiB  uint64            `json:"mem_mib,omitempty"`
	DiskGiB int64             `json:"disk_gib,omitempty"`
	Sockets map[string]string `json:"sockets,omitempty"` // endpoints: DOCKER_HOST for docker
	Mounts  []string          `json:"mounts,omitempty"`
	Error   string            `json:"error,omitempty"`
}

func toMachineStatus(i machine.Info) machineStatus {
	ms := machineStatus{Name: i.Name, State: i.State.String(), CPUs: i.Config.CPUs, MemMiB: i.Config.MemMiB, DiskGiB: i.Config.DiskGiB}
	if st := i.Status; st != nil {
		started := st.Started
		ms.PID, ms.Started, ms.BootMS, ms.CPUs, ms.MemMiB, ms.Mounts = st.PID, &started, st.BootMS, st.CPUs, st.MemMiB, st.Mounts
		ms.Sockets = map[string]string{}
		for k, p := range st.Sockets {
			ms.Sockets[k] = machine.Endpoint(p)
		}
	}
	return ms
}

// nativeMachineStatus is the Linux host engine's state.
func nativeMachineStatus(name string) machineStatus {
	engine, buildkit := machine.NativeSockets()
	ms := machineStatus{Name: name, State: "running", Native: true,
		Sockets: map[string]string{"docker": "unix://" + engine, "buildkitd": "unix://" + buildkit}}
	if err := machine.CheckSocket(engine, "sax-engine"); err != nil {
		ms.State, ms.Error = "unreachable", err.Error()
		if errors.Is(err, machine.ErrNotRunning) {
			ms.State = "stopped"
		}
	} else if err := machine.CheckSocket(buildkit, "sax-buildkitd"); err != nil {
		ms.Error = err.Error() // the engine runs; only builds are unavailable
	}
	return ms
}

// onNative answers for Linux, where machine name is the host engine.
func onNative(name string) (machineStatus, error) {
	if !machine.Native(name) {
		return machineStatus{}, errNoMachines(name)
	}
	return nativeMachineStatus(name), nil
}

func cmMachineStatus(_ context.Context, a toolArgs) (any, error) {
	name := a.machineName()
	if machine.NativeOnly() {
		return onNative(name)
	}
	m, err := newMachineManager()
	if err != nil {
		return nil, err
	}
	info, err := m.Status(name)
	if err != nil {
		return nil, err
	}
	return toMachineStatus(info), nil
}

func cmMachineList(_ context.Context, _ toolArgs) (any, error) {
	if machine.NativeOnly() {
		return []machineStatus{nativeMachineStatus(machine.DefaultName)}, nil
	}
	m, err := newMachineManager()
	if err != nil {
		return nil, err
	}
	list, err := m.List()
	if err != nil {
		return nil, err
	}
	out := make([]machineStatus, 0, len(list))
	for _, i := range list {
		out = append(out, toMachineStatus(i))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// startConfig is the machine's saved config with the call's overrides.
func startConfig(m machineManager, name string, a toolArgs) (machine.Config, error) {
	cfg, ok, err := m.LoadConfig(name)
	if err != nil {
		return machine.Config{}, err
	}
	if !ok {
		cfg = machine.DefaultConfig()
	}
	cfg.CPUs = uint(a.integer("cpus", int(cfg.CPUs)))
	cfg.MemMiB = uint64(a.integer("mem", int(cfg.MemMiB)))
	cfg.DiskGiB = int64(a.integer("disk", int(cfg.DiskGiB)))
	if a.boolean("no_home") {
		cfg.ShareHome = false
	}
	return cfg, cfg.Validate()
}

func cmMachineStart(ctx context.Context, a toolArgs) (any, error) {
	name := a.machineName()
	if machine.NativeOnly() {
		return nil, fmt.Errorf("on Linux the engine is a systemd service: sudo systemctl start sax-engine sax-buildkitd")
	}
	if err := machine.ValidName(name); err != nil {
		return nil, err
	}
	m, err := newMachineManager()
	if err != nil {
		return nil, err
	}
	if cur, err := m.Status(name); err == nil && cur.State == machine.Running {
		return toMachineStatus(cur), nil
	}
	cfg, err := startConfig(m, name, a)
	if err != nil {
		return nil, err
	}
	assets, err := findMachineAssets(ctx)
	if err != nil {
		return nil, err
	}
	info, err := m.Start(name, cfg, assets, machine.StartTimeout())
	if err != nil {
		return nil, err
	}
	return toMachineStatus(info), nil
}

func cmMachineStop(_ context.Context, a toolArgs) (any, error) {
	name := a.machineName()
	if machine.NativeOnly() {
		return nil, fmt.Errorf("on Linux the engine is a systemd service: sudo systemctl stop sax-engine sax-buildkitd")
	}
	m, err := newMachineManager()
	if err != nil {
		return nil, err
	}
	if err := m.Stop(name, machine.StopTimeout()); err != nil {
		return nil, err
	}
	info, err := m.Status(name)
	if err != nil {
		return nil, err
	}
	return toMachineStatus(info), nil
}

var machineTools = []cmTool{
	{name: "sax_cm_machine_status", desc: "State of a sax machine (the Linux VM containers run in; on Linux the host engine) as JSON: " +
		"state, pid, cpus, memory, boot time, socket endpoints (docker = DOCKER_HOST), shares.",
		props: props(), run: cmMachineStatus},
	{name: "sax_cm_machine_list", desc: "List sax machines and their state as JSON.",
		props: map[string]interface{}{}, run: cmMachineList},
	{name: "sax_cm_machine_start", desc: "Start a sax machine (idempotent: a running one is reported as is). " +
		"cpus/mem apply on each start, disk when the data disk is created.",
		props: props("cpus", intProp("vCPUs"), "mem", intProp("Memory in MiB"), "disk", intProp("Data disk GiB"),
			"no_home", boolProp("Do not share $HOME")),
		timeout: longCMTimeout, run: cmMachineStart},
	{name: "sax_cm_machine_stop", desc: "Stop a sax machine; its containers stop with it.",
		props: props(), timeout: longCMTimeout, run: cmMachineStop},
}
