package proto

import (
	"errors"
	"fmt"
	"regexp"
)

// A pod VM holds several containers, as Kubernetes' pod sandbox VMs do: the
// first container (the sandbox) boots the VM with Setup.Pod set, and the
// others join it with Add, each with its own root, and leave with Remove.
// Their processes name their container in Request.Container.
const (
	TypeAdd    byte = 14 // host->guest, control: JSON Member; TypeOK or TypeError
	TypeRemove byte = 15 // host->guest, control: JSON Member (ID only); TypeOK or TypeError
)

// MembersDir holds the members' directories in the shared directory: each
// has its root at MembersDir/N/rootfs and its binds at MembersDir/N/m/I.
const MembersDir = "c"

// Member is a container joining (or leaving) a pod VM.
type Member struct {
	ID string `json:"id"`
	// Dir is the member's directory in the shared directory (c/N)
	Dir   string `json:"dir,omitempty"`
	Setup Setup  `json:"setup,omitempty"`
}

// memberID is what a member ID may be: containerd's IDs, never a path.
var memberID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// MemberDir is member n's directory in the shared directory.
func MemberDir(n int) string { return fmt.Sprintf("%s/%d", MembersDir, n) }

var memberDir = regexp.MustCompile(`^` + MembersDir + `/[0-9]{1,6}$`)

// Validate refuses a Member the guest must not act on: an ID that isn't
// one, a directory outside the members' directory, binds outside its own
// directory, or a network setup (the sandbox owns the network).
func (m Member) Validate() error {
	if !memberID.MatchString(m.ID) {
		return fmt.Errorf("member id %q is invalid", m.ID)
	}
	if !memberDir.MatchString(m.Dir) {
		return fmt.Errorf("member directory %q is invalid", m.Dir)
	}
	if len(m.Setup.Net) > 0 || m.Setup.Pod {
		return errors.New("a member can't set up the network or a pod")
	}
	for _, mt := range m.Setup.Mounts {
		if mt.Bind && !localPath(mt.Source) {
			return fmt.Errorf("bind source %q is outside the shared directory", mt.Source)
		}
		if mt.Bind && !within(mt.Source, m.Dir) {
			return fmt.Errorf("bind source %q is outside the member's directory", mt.Source)
		}
	}
	return m.Setup.Validate()
}

// ValidateRemove checks a Remove request: only its ID counts.
func (m Member) ValidateRemove() error {
	if !memberID.MatchString(m.ID) {
		return fmt.Errorf("member id %q is invalid", m.ID)
	}
	return nil
}
