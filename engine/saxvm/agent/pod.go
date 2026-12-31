//go:build linux

package agent

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/asc/sax/engine/saxvm/seccomp"
)

// In a pod VM (Setup.Pod) the agent keeps the share and the initramfs: each
// container, the sandbox's included, has its root in the share and its
// processes run chrooted there. The VM stays the boundary to the host, as
// for a VM of one container; inside it, the pod's containers share the
// network, IPC and PID namespaces, as a pod with shareProcessNamespace does.
// A member's processes are in a cgroup of its own, so its init's exit ends
// them alone, and the sandbox's ends the VM's.

// member is a container that joined the pod VM.
type member struct {
	root     string
	filter   *seccomp.Filter
	cgroup   string
	initSeen bool
}

// admitted is what a process runs with: its container's root, filter and
// cgroup ("" for the VM's own container).
type admitted struct {
	root    string
	filter  *seccomp.Filter
	lastCap int
	cgroup  string
}

// addMember sets up a container joining the pod: its root, mounts and
// cgroup.
func (a *agent) addMember(b []byte) error {
	var m proto.Member
	if err := proto.DecodeJSON(b, &m); err != nil {
		return err
	}
	if err := m.Validate(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.pod || !a.ready {
		return errors.New("this VM is not a pod's, or it is not set up")
	}
	if _, ok := a.members[m.ID]; ok {
		return fmt.Errorf("container %s is already in the pod", m.ID)
	}
	root := filepath.Join(a.share, m.Dir, proto.RootfsDir)
	mb, err := prepareMember(a.share, root, a.cgroups, m)
	if err != nil {
		_ = unix.Unmount(root, unix.MNT_DETACH)
		return err
	}
	if a.members == nil {
		a.members = map[string]*member{}
	}
	a.members[m.ID] = mb
	return nil
}

func prepareMember(share, root, cgroups string, m proto.Member) (*member, error) {
	if err := setupRoot(share, root, m.Setup); err != nil {
		return nil, err
	}
	mb := &member{root: root}
	if m.Setup.Seccomp != nil {
		f, err := seccomp.Compile(m.Setup.Seccomp, seccomp.Native)
		if err != nil {
			return nil, err
		}
		mb.filter = f
	}
	if err := maskPaths(root, m.Setup.Masked, "/dev/null"); err != nil {
		return nil, err
	}
	if err := readonlyPaths(root, m.Setup.ReadonlyPaths); err != nil {
		return nil, err
	}
	cg, err := newCgroup(cgroups, m.ID)
	if err != nil {
		return nil, err
	}
	mb.cgroup = cg
	return mb, nil
}

// removeMember ends a member's processes and takes its root away; the
// host then frees what it shared for it.
func (a *agent) removeMember(b []byte) error {
	var m proto.Member
	if err := proto.DecodeJSON(b, &m); err != nil {
		return err
	}
	if err := m.ValidateRemove(); err != nil {
		return err
	}
	a.mu.Lock()
	mb, ok := a.members[m.ID]
	delete(a.members, m.ID)
	a.mu.Unlock()
	if !ok {
		return nil // never joined, or gone already
	}
	errCg := removeCgroup(mb.cgroup, cgroupDrain)
	if err := unix.Unmount(mb.root, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) {
		return errors.Join(errCg, fmt.Errorf("unmount the root of %s: %w", m.ID, err))
	}
	return errCg
}

// admit lets a process run once its container is set up (its init only
// once), and gives what it runs with.
func (a *agent) admit(container, id string) (admitted, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ready {
		return admitted{}, fmt.Errorf("the container is not set up")
	}
	if container == "" {
		if id == "init" {
			if a.initSeen {
				return admitted{}, fmt.Errorf("the container's process has already run")
			}
			a.initSeen = true
		}
		return admitted{root: a.root, filter: a.filter, lastCap: a.lastCap}, nil
	}
	mb, ok := a.members[container]
	if !ok {
		return admitted{}, fmt.Errorf("container %s is not in this VM", container)
	}
	if id == "init" {
		if mb.initSeen {
			return admitted{}, fmt.Errorf("the process of container %s has already run", container)
		}
		mb.initSeen = true
	}
	return admitted{root: mb.root, filter: mb.filter, lastCap: a.lastCap, cgroup: mb.cgroup}, nil
}
