//go:build linux

package shim

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/containerd/cgroups/v3"
	cgstats "github.com/containerd/cgroups/v3/cgroup2/stats"
	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/log"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/hostnet"
	"github.com/asc/sax/engine/saxvm/plan"
	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/asc/sax/engine/saxvm/vmm"
)

const (
	setupTimeout  = 10 * time.Second
	powerOffGrace = 3 * time.Second
	cgroupRoot    = "/sys/fs/cgroup"
)

// NewCreator boots containers' VMs with cfg, or fails each create with
// cfgErr when the VM's parts are missing.
func NewCreator(cfg vmm.Config, cfgErr error) Creator {
	return func(ctx context.Context, r *taskAPI.CreateTaskRequest, p plan.Plan, sp *specs.Spec) (guest, error) {
		if cfgErr != nil {
			return nil, cfgErr
		}
		ns, err := namespaces.NamespaceRequired(ctx)
		if err != nil {
			return nil, err
		}
		return createVM(ctx, cfg, StateDir(StateRoot, ns, r.ID), r, p, sp)
	}
}

func createVM(ctx context.Context, cfg vmm.Config, dir string, r *taskAPI.CreateTaskRequest, p plan.Plan, sp *specs.Spec) (_ guest, err error) {
	nsPath, err := netnsPath(sp)
	if err != nil {
		return nil, err
	}
	h, err := newHostSide(dir)
	if err != nil {
		return nil, err
	}
	g := &vmGuest{host: h, oom: make(chan struct{}, 1), replies: make(chan ctlReply, 1)}
	defer func() {
		if err != nil {
			_ = g.Shutdown(context.WithoutCancel(ctx))
		}
	}()
	bundleRoot := sp.Root.Path
	if !filepath.IsAbs(bundleRoot) {
		bundleRoot = filepath.Join(r.Bundle, bundleRoot)
	}
	if err := h.mountRootfs(mount.FromProto(r.Rootfs), bundleRoot); err != nil {
		return nil, err
	}
	if err := h.bind(p.Binds); err != nil {
		return nil, err
	}
	if p.Setup.Pod {
		if err := h.preparePod(); err != nil {
			return nil, err
		}
	}
	if err := h.seal(); err != nil {
		return nil, err
	}
	if p.Setup.Pod {
		if err := h.sealPod(); err != nil {
			return nil, err
		}
	}
	nics, err := hostnet.Setup(nsPath)
	if err != nil {
		return nil, fmt.Errorf("network: %w", err)
	}
	defer func() {
		for _, n := range nics {
			n.Tap.Close() // the VMM has its own copy
		}
	}()
	initrd, err := vmm.Initrd(filepath.Join(StateRoot, "cache"), cfg.Agent)
	if err != nil {
		return nil, err
	}
	spec := vmm.Spec{Dir: dir, ShareDir: h.share, Initrd: initrd}
	setup := p.Setup
	for _, n := range nics {
		spec.NICs = append(spec.NICs, vmm.NIC{Tap: n.Tap, MAC: n.Link.MAC})
		setup.Net = append(setup.Net, n.Link)
	}
	g.cfg = sizeVM(cfg, sp)
	g.cpus, g.memMiB = g.cfg.CPUs, g.cfg.MemoryMiB
	vm, ctl, err := vmm.Start(ctx, g.cfg, spec)
	if err != nil {
		return nil, err
	}
	g.vm, g.ctl, g.api = vm, ctl, vmm.NewAPI(vmm.APISocket(dir))
	writePids(dir, vm)
	g.cg = joinCgroup(ctx, sp, vm)
	if err := sendSetup(ctl, setup); err != nil {
		return nil, fmt.Errorf("%w%s", err, vmm.ConsoleTail(dir))
	}
	g.caller = &ctlCaller{ctl: ctl, wmu: &g.ctlMu, replies: g.replies, done: vm.Done(), timeout: setupTimeout}
	go g.readControl()
	return g, nil
}

// netnsPath is the container's network namespace; a VM can't run in the
// host's.
func netnsPath(sp *specs.Spec) (string, error) {
	if sp.Linux != nil {
		for _, ns := range sp.Linux.Namespaces {
			if ns.Type == specs.NetworkNamespace {
				return ns.Path, nil
			}
		}
	}
	return "", errors.New("a container in its own VM (isolation vm) can't use the host's network")
}

// writePids records the VM's processes, so the manager can clean up after a
// shim that died.
func writePids(dir string, vm *vmm.VM) {
	for name, pid := range map[string]int{"vmm.pid": vm.Pid(), "virtiofsd.pid": vm.VirtiofsdPid()} {
		_ = os.WriteFile(filepath.Join(dir, name), []byte(strconv.Itoa(pid)), 0o600)
	}
}

// joinCgroup puts the VMM and virtiofsd in the container's cgroup, for its
// stats; without cgroup v2 the container runs without them.
func joinCgroup(ctx context.Context, sp *specs.Spec, vm *vmm.VM) *vmCgroup {
	if sp.Linux == nil || sp.Linux.CgroupsPath == "" || cgroups.Mode() != cgroups.Unified {
		return nil
	}
	m, err := newCgroup(cgroupRoot, sp.Linux.CgroupsPath, vm.Pid(), vm.VirtiofsdPid())
	if err != nil {
		log.G(ctx).WithError(err).Warn("saxvm: no cgroup for the VM, so no stats")
		return nil
	}
	return m
}

func sendSetup(ctl net.Conn, s proto.Setup) error {
	_ = ctl.SetDeadline(time.Now().Add(setupTimeout))
	defer ctl.SetDeadline(time.Time{})
	if err := proto.WriteJSON(ctl, proto.TypeSetup, s); err != nil {
		return fmt.Errorf("set up the container: %w", err)
	}
	typ, b, err := proto.ReadFrame(ctl)
	if err != nil {
		return fmt.Errorf("set up the container: %w", err)
	}
	if typ != proto.TypeOK {
		return fmt.Errorf("set up the container: %s", b)
	}
	return nil
}

// vmGuest is a container's VM.
type vmGuest struct {
	vm       *vmm.VM
	cfg      vmm.Config // as booted
	cpus     int        // now (Resize, under the container's opMu)
	memMiB   int
	api      *vmm.API
	ctl      net.Conn
	ctlMu    sync.Mutex // writes to ctl
	oomCount atomic.Int64
	oom      chan struct{}
	cg       *vmCgroup
	host     *hostSide
	stopOnce sync.Once
	mu       sync.Mutex
	released bool
	// a pod VM's: the agent's answers to control requests, and the
	// members that joined so far (their directories' numbers)
	replies chan ctlReply
	caller  *ctlCaller
	joined  atomic.Int64
}

func (g *vmGuest) Dial(ctx context.Context) (net.Conn, error) {
	return vmm.Dial(ctx, g.vm.Vsock(), proto.ProcessPort)
}

func (g *vmGuest) Pid() int              { return g.vm.Pid() }
func (g *vmGuest) Kill()                 { g.vm.Kill() }
func (g *vmGuest) Done() <-chan struct{} { return g.vm.Done() }

// Stats is the VM's cgroup on the host, with the guest's OOM kills (the
// engine reads OOMKilled there); without a cgroup, only those.
func (g *vmGuest) Stats(context.Context) (any, error) {
	m := &cgstats.Metrics{}
	if g.cg != nil {
		var err error
		if m, err = g.cg.stat(); err != nil {
			return nil, err
		}
	}
	return withOOM(m, uint64(g.oomCount.Load())), nil
}

// Shutdown powers the VM off (killing it after a grace period) once, then
// releases the host side; a release that fails is retried on the next call.
func (g *vmGuest) Shutdown(context.Context) error {
	g.stopOnce.Do(g.stopVM)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released {
		return nil
	}
	if err := g.host.release(); err != nil {
		return err
	}
	g.released = true
	return nil
}

func (g *vmGuest) stopVM() {
	if g.vm != nil {
		if g.ctl != nil {
			_ = g.sendControl(proto.TypePowerOff)
		}
		select {
		case <-g.vm.Done():
		case <-time.After(powerOffGrace):
		}
		g.vm.Kill()
	}
	if g.ctl != nil {
		g.ctl.Close()
	}
	if g.cg != nil {
		_ = g.cg.remove()
	}
}
