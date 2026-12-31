//go:build linux

package shim

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/log"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/plan"
	"github.com/asc/sax/engine/saxvm/proto"
)

// Join adds a container to the pod's VM: the host shares its root and
// binds under share/c/N, and the agent sets it up there.
func (g *vmGuest) Join(ctx context.Context, r *taskAPI.CreateTaskRequest, p plan.Plan, sp *specs.Spec) (guest, error) {
	if g.caller == nil {
		return nil, errors.New("the VM is not up")
	}
	n := int(g.joined.Add(1) - 1)
	dir := proto.MemberDir(n)
	mp := p.ForMember(dir)
	bundleRoot := sp.Root.Path
	if !filepath.IsAbs(bundleRoot) {
		bundleRoot = filepath.Join(r.Bundle, bundleRoot)
	}
	undo, err := g.host.addMember(n, mount.FromProto(r.Rootfs), bundleRoot, mp.Binds)
	if err != nil {
		return nil, fmt.Errorf("share the container with the pod's VM: %w", err)
	}
	if err := g.caller.call(ctx, proto.TypeAdd, proto.Member{ID: r.ID, Dir: dir, Setup: mp.Setup}); err != nil {
		return nil, errors.Join(fmt.Errorf("join the pod's VM: %w", err), undo())
	}
	leave := func(ctx context.Context) error {
		// the host side goes whatever the guest answers: an agent that
		// fails to let go keeps its view, never the host's mounts
		if err := g.caller.call(ctx, proto.TypeRemove, proto.Member{ID: r.ID}); err != nil {
			log.G(ctx).WithError(err).Warnf("saxvm: container %s leaving the pod's VM", r.ID)
		}
		return undo()
	}
	return newMemberGuest(g, leave), nil
}
