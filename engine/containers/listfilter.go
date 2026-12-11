package containers

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
)

// psFilterKeys are dockerd's docker ps filters.
var psFilterKeys = map[string]bool{
	"id": true, "name": true, "label": true, "status": true, "exited": true, "health": true, "ancestor": true,
	"before": true, "since": true, "volume": true, "network": true, "publish": true, "expose": true,
	"isolation": true, "is-task": true,
}

// filter is docker ps --filter.
type filter struct {
	f             map[string][]string
	before, since time.Time // zero: no bound
}

// newFilter validates f; before and since name containers, found by get.
func newFilter(f map[string][]string, get func(string) (Record, error)) (filter, error) {
	out := filter{f: f}
	for k := range f {
		if !psFilterKeys[k] {
			return filter{}, errs.Invalid("invalid filter '" + k + "'")
		}
	}
	for _, h := range f["health"] {
		if err := container.ValidateHealthStatus(container.HealthStatus(h)); err != nil {
			return filter{}, errs.Invalid(err.Error())
		}
	}
	for _, s := range f["status"] {
		if err := container.ValidateContainerState(container.ContainerState(s)); err != nil {
			return filter{}, errs.Invalid(err.Error())
		}
	}
	for _, e := range f["exited"] {
		if _, err := strconv.Atoi(e); err != nil {
			return filter{}, errs.Invalid(fmt.Sprintf("invalid filter 'exited=%s'", e))
		}
	}
	for _, v := range f["is-task"] {
		if _, err := strconv.ParseBool(v); err != nil {
			return filter{}, errs.Invalid(fmt.Sprintf("invalid filter 'is-task=%s'", v))
		}
	}
	for _, key := range []string{"publish", "expose"} {
		for _, v := range f[key] {
			if _, err := network.ParsePortRange(v); err != nil {
				return filter{}, errs.Invalid(fmt.Sprintf("invalid filter '%s=%s': %v", key, v, err))
			}
		}
	}
	var err error
	if out.before, err = boundTime(f["before"], get); err != nil {
		return filter{}, err
	}
	if out.since, err = boundTime(f["since"], get); err != nil {
		return filter{}, err
	}
	return out, nil
}

// boundTime is the creation time of the container a before/since value
// names (the last one wins, as in dockerd).
func boundTime(refs []string, get func(string) (Record, error)) (time.Time, error) {
	var t time.Time
	for _, ref := range refs {
		r, err := get(ref)
		if err != nil {
			return time.Time{}, err
		}
		t = r.Created
	}
	return t, nil
}

// wantsStopped: these filters list stopped containers even without
// --all, like dockerd.
func (fl filter) wantsStopped() bool {
	return len(fl.f["exited"]) > 0 || len(fl.f["status"]) > 0 || !fl.since.IsZero() || !fl.before.IsZero()
}

func (fl filter) ok(r Record) bool {
	if !fl.before.IsZero() && !r.Created.Before(fl.before) || !fl.since.IsZero() && !r.Created.After(fl.since) {
		return false
	}
	return anyMatch(fl.f["id"], func(v string) bool { return strings.HasPrefix(r.ID, v) }) &&
		anyMatch(fl.f["name"], func(v string) bool { return strings.Contains("/"+r.Name, v) }) &&
		anyMatch(fl.f["status"], func(v string) bool { return string(r.State.Status) == v }) &&
		anyMatch(fl.f["exited"], func(v string) bool {
			return r.State.Status == container.StateExited && strconv.Itoa(r.State.ExitCode) == v
		}) &&
		anyMatch(fl.f["health"], func(v string) bool { return string(healthStatus(r)) == v }) &&
		allMatch(fl.f["label"], func(v string) bool { return hasLabel(r.Config.Labels, v) }) &&
		anyMatch(fl.f["ancestor"], func(v string) bool { return isAncestor(r, v) }) &&
		anyMatch(fl.f["volume"], func(v string) bool { return usesVolume(r, v) }) &&
		anyMatch(fl.f["network"], func(v string) bool { return onNetwork(r, v) }) &&
		anyMatch(fl.f["publish"], func(v string) bool { return publishes(r, v) }) &&
		anyMatch(fl.f["expose"], func(v string) bool { return exposes(r, v) }) &&
		anyMatch(fl.f["isolation"], func(v string) bool { return v == "default" || v == "" }) &&
		anyMatch(fl.f["is-task"], func(v string) bool { b, _ := strconv.ParseBool(v); return !b })
}

// isAncestor: the container runs the image named or ID-prefixed by v.
func isAncestor(r Record, v string) bool {
	if hex := strings.TrimPrefix(v, "sha256:"); hex != "" && strings.HasPrefix(strings.TrimPrefix(r.ImageID, "sha256:"), hex) {
		return true
	}
	named, err := reference.ParseNormalizedNamed(v)
	if err != nil {
		return false
	}
	want := reference.TagNameOnly(named).String()
	if want == r.ImageName {
		return true
	}
	if cfg, err := reference.ParseNormalizedNamed(r.Config.Image); err == nil {
		return reference.TagNameOnly(cfg).String() == want
	}
	return false
}

// usesVolume: dockerd matches a mount's name or its destination.
func usesVolume(r Record, v string) bool {
	for _, m := range r.Mounts {
		if m.Destination == v || (m.Source == v && m.Type == "volume") {
			return true
		}
	}
	return false
}

// onNetwork: a network name, or a prefix of its ID.
func onNetwork(r Record, v string) bool {
	if _, ok := r.Networks[v]; ok {
		return true
	}
	for _, e := range r.Networks {
		if e.NetworkID != "" && strings.HasPrefix(e.NetworkID, v) {
			return true
		}
	}
	return false
}

// publishes: a published host port (or range) with its protocol.
func publishes(r Record, v string) bool {
	pr, err := network.ParsePortRange(v)
	if err != nil {
		return false
	}
	for _, m := range r.Ports {
		if string(pr.Proto()) == m.Proto && m.HostPort >= pr.Start() && m.HostPort <= pr.End() {
			return true
		}
	}
	return false
}

// exposes: an exposed container port (or range) with its protocol.
func exposes(r Record, v string) bool {
	pr, err := network.ParsePortRange(v)
	if err != nil {
		return false
	}
	for p := range r.Config.ExposedPorts {
		if p.Proto() == pr.Proto() && p.Num() >= pr.Start() && p.Num() <= pr.End() {
			return true
		}
	}
	return false
}
