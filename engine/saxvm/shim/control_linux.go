//go:build linux

package shim

import (
	"context"
	"fmt"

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

func (g *vmGuest) sendControl(typ byte) error {
	g.ctlMu.Lock()
	defer g.ctlMu.Unlock()
	return proto.WriteFrame(g.ctl, typ, nil)
}

func (g *vmGuest) OOM() <-chan struct{} { return g.oom }

func (g *vmGuest) Pause(ctx context.Context) error  { return g.api.Pause(ctx) }
func (g *vmGuest) Resume(ctx context.Context) error { return g.api.Resume(ctx) }

// Resize hotplugs CPUs and memory, then has the agent bring them online.
func (g *vmGuest) Resize(ctx context.Context, res *specs.LinuxResources) error {
	cpus, mem := resizeTo(g.cfg, res)
	if cpus == 0 && mem == 0 {
		return nil
	}
	if err := g.api.Resize(ctx, cpus, mem); err != nil {
		return fmt.Errorf("resize the VM: %w", err)
	}
	if err := g.sendControl(proto.TypeOnline); err != nil {
		return fmt.Errorf("resize the VM: %w", err)
	}
	return nil
}
