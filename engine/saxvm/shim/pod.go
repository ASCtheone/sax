package shim

import (
	"fmt"

	"github.com/containerd/errdefs"

	"github.com/asc/sax/engine/saxvm/plan"
)

// reserve claims id for a Create. A shim runs one VM: a container of its
// own, or a pod's sandbox and the members that join it, which need their
// sandbox (its VM up) here. It returns the pod VM a member joins.
func (s *Service) reserve(id string, role plan.Role, sandbox string) (podGuest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.cs[id]; ok || s.creating[id] {
		return nil, errExists("container " + id)
	}
	var pod podGuest
	if role == plan.Member {
		sb, ok := s.cs[sandbox]
		if !ok || sb.member {
			return nil, fmt.Errorf("container %s joins the VM of %s, which this shim doesn't run: %w", id, sandbox, errdefs.ErrFailedPrecondition)
		}
		if pod, ok = sb.guest.(podGuest); !ok || !sb.pod {
			return nil, fmt.Errorf("container %s joins %s, whose VM isn't a pod's: %w", id, sandbox, errdefs.ErrFailedPrecondition)
		}
		if _, _, done := sb.init.exit(); done {
			return nil, fmt.Errorf("container %s joins %s, which has exited: %w", id, sandbox, errdefs.ErrFailedPrecondition)
		}
	} else if len(s.cs) > 0 || len(s.creating) > 0 {
		return nil, errExists("container " + id + ": this shim's VM")
	}
	s.creating[id] = true
	return pod, nil
}

func (s *Service) unreserve(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.creating, id)
}
