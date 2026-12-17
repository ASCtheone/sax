//go:build linux

package shim

import (
	"context"
	"fmt"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/proto"
)

// readControl reads what the agent reports on the control connection until
// it closes. The guest is untrusted: frames are size-checked by proto, and
// only an OOM count is acted on, by counting it.
func (g *vmGuest) readControl() {
	for {
		typ, b, err := proto.ReadFrame(g.ctl)
		if err != nil {
			return
		}
		if typ != proto.TypeOOM {
			continue
		}
		n, err := proto.Code(b)
		if err != nil || int64(n) <= g.oomCount.Load() {
			continue
		}
		g.oomCount.Store(int64(n))
		select {
		case g.oom <- struct{}{}:
		default: // one pending notice covers several kills
		}
	}
}

// controlWriteTimeout bounds a write on the control connection: a guest
// that stops reading must not hang the host (PowerOff on Delete).
const controlWriteTimeout = 2 * time.Second

func (g *vmGuest) sendControl(typ byte) error { return g.sendFrame(typ, nil) }

func (g *vmGuest) sendFrame(typ byte, b []byte) error {
	g.ctlMu.Lock()
	defer g.ctlMu.Unlock()
	_ = g.ctl.SetWriteDeadline(time.Now().Add(controlWriteTimeout))
	return proto.WriteFrame(g.ctl, typ, b)
}

// sendTime sets the guest's wall clock to t.
func (g *vmGuest) sendTime(t time.Time) error {
	return g.sendFrame(proto.TypeSetTime, proto.TimeBytes(t))
}

func (g *vmGuest) OOM() <-chan struct{} { return g.oom }

func (g *vmGuest) Pause(ctx context.Context) error  { return g.api.Pause(ctx) }
func (g *vmGuest) Resume(ctx context.Context) error { return g.api.Resume(ctx) }

// Resize hotplugs CPUs and memory, then has the agent bring them online.
func (g *vmGuest) Resize(ctx context.Context, res *specs.LinuxResources) error {
	cpus, mem, err := resizeTo(g.cfg, res)
	if err != nil {
		return err
	}
	if cpus == g.cpus {
		cpus = 0
	}
	if mem == g.memMiB {
		mem = 0
	}
	if cpus == 0 && mem == 0 {
		return nil
	}
	if err := g.api.Resize(ctx, cpus, mem); err != nil {
		return fmt.Errorf("resize the VM: %w", err)
	}
	if cpus > 0 {
		g.cpus = cpus
	}
	if mem > 0 {
		g.memMiB = mem
	}
	if err := g.sendControl(proto.TypeOnline); err != nil {
		return fmt.Errorf("resize the VM: %w", err)
	}
	return nil
}
