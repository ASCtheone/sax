package shim

import (
	"github.com/asc/sax/engine/saxvm/plan"
)

// groupID is the shim a container's task goes to: its pod's sandbox's,
// whose VM it joins, else its own. containerd starts the shim in the
// container's bundle, so the spec is read from there, as runc's shim
// manager does for its group annotation.
func groupID(bundle, id string) string {
	sp, err := readSpec(bundle)
	if err != nil {
		return id // the task's Create reports the bad spec
	}
	if role, sb := plan.RoleOf(sp, id); role == plan.Member {
		return sb
	}
	return id
}
