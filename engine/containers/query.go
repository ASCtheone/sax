package containers

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

const (
	storageDriver = "overlayfs"
	zeroTimeText  = "0001-01-01T00:00:00Z"
)

// ListContainers implements api.ContainerBackend (docker ps).
func (m *Manager) ListContainers(_ context.Context, o api.ContainerListOptions) ([]container.Summary, error) {
	match, err := newFilter(o.Filters)
	if err != nil {
		return nil, err
	}
	now := m.now()
	out := []container.Summary{}
	for _, r := range m.store.List() {
		running := r.State.Status == container.StateRunning || r.State.Status == container.StateRestarting
		if !o.All && o.Limit <= 0 && !running && !match.wantsStopped() {
			continue
		}
		if !match.ok(r) {
			continue
		}
		sum := summary(r, now)
		sum.Mounts = m.mountPoints(r)
		out = append(out, sum)
		if o.Limit > 0 && len(out) == o.Limit {
			break
		}
	}
	return out, nil
}

func summary(r Record, now time.Time) container.Summary {
	s := container.Summary{
		ID: r.ID, Names: []string{"/" + r.Name}, Image: r.Config.Image, ImageID: r.ImageID,
		Command: commandText(r.Path, r.Args), Created: r.Created.Unix(), Ports: portSummary(r, r.State.Status == container.StateRunning),
		Labels: nonNilMap(r.Config.Labels), State: r.State.Status, Status: statusText(r.State, now),
		Mounts:          []container.MountPoint{},
		NetworkSettings: &container.NetworkSettingsSummary{Networks: endpointSettings(r)},
	}
	s.HostConfig.NetworkMode = string(r.HostConfig.NetworkMode)
	if h := r.State.Health; h != nil {
		s.Health = &container.HealthSummary{Status: h.Status, FailingStreak: h.FailingStreak}
	}
	return s
}

// endpointSettings is Docker's view of r's networks.
func endpointSettings(r Record) map[string]*network.EndpointSettings {
	out := make(map[string]*network.EndpointSettings, len(r.Networks))
	for name, e := range r.Networks {
		s := &network.EndpointSettings{NetworkID: e.NetworkID, Aliases: nonNilSlice(e.Aliases)}
		if e.IPv4.IsValid() {
			s.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: e.IPv4}
		}
		if e.attached() {
			s.EndpointID, s.Gateway, s.IPAddress, s.IPPrefixLen = e.EndpointID, e.Gateway, e.IP.Addr(), e.IP.Bits()
			s.MacAddress, _ = parseMAC(e.MAC)
			s.DNSNames = dnsNames(r, e)
		}
		out[name] = s
	}
	return out
}

func parseMAC(s string) (network.HardwareAddr, error) {
	if s == "" {
		return nil, nil
	}
	hw, err := net.ParseMAC(s)
	return network.HardwareAddr(hw), err
}

func commandText(path string, args []string) string {
	return strings.TrimSpace(path + " " + strings.Join(args, " "))
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// filter is docker ps --filter: id, name, label, status, exited, health.
type filter struct{ f map[string][]string }

func newFilter(f map[string][]string) (filter, error) {
	for k := range f {
		switch k {
		case "id", "name", "label", "status", "exited", "health":
		default:
			return filter{}, errs.Invalid("invalid filter '" + k + "': not supported by sax yet")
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
	return filter{f: f}, nil
}

// wantsStopped: a status or exited filter lists stopped containers even
// without --all, like dockerd.
func (fl filter) wantsStopped() bool {
	return len(fl.f["exited"]) > 0 || len(fl.f["status"]) > 0
}

func (fl filter) ok(r Record) bool {
	return anyMatch(fl.f["id"], func(v string) bool { return strings.HasPrefix(r.ID, v) }) &&
		anyMatch(fl.f["name"], func(v string) bool { return strings.Contains("/"+r.Name, v) }) &&
		anyMatch(fl.f["status"], func(v string) bool { return string(r.State.Status) == v }) &&
		anyMatch(fl.f["exited"], func(v string) bool {
			return r.State.Status == container.StateExited && strconv.Itoa(r.State.ExitCode) == v
		}) &&
		anyMatch(fl.f["health"], func(v string) bool { return string(healthStatus(r)) == v }) &&
		allMatch(fl.f["label"], func(v string) bool { return hasLabel(r.Config.Labels, v) })
}

func anyMatch(vals []string, fn func(string) bool) bool {
	if len(vals) == 0 {
		return true
	}
	for _, v := range vals {
		if fn(v) {
			return true
		}
	}
	return false
}

func allMatch(vals []string, fn func(string) bool) bool {
	for _, v := range vals {
		if !fn(v) {
			return false
		}
	}
	return true
}

func hasLabel(labels map[string]string, want string) bool {
	k, v, withValue := strings.Cut(want, "=")
	got, ok := labels[k]
	return ok && (!withValue || got == v)
}

// InspectContainer implements api.ContainerBackend.
func (m *Manager) InspectContainer(_ context.Context, ref string) (container.InspectResponse, error) {
	r, err := m.store.Get(ref)
	if err != nil {
		return container.InspectResponse{}, err
	}
	cfg, hc := r.Config, r.HostConfig
	st := r.State
	return container.InspectResponse{
		ID: r.ID, Created: r.Created.Format(time.RFC3339Nano), Path: r.Path, Args: nonNilSlice(r.Args),
		State: &container.State{
			Status: st.Status, Running: st.Status == container.StateRunning || st.Status == container.StateRestarting,
			Restarting: st.Status == container.StateRestarting, Dead: st.Status == container.StateDead, Health: st.Health,
			Pid: st.Pid, ExitCode: st.ExitCode, Error: st.Error,
			StartedAt: timeText(st.StartedAt), FinishedAt: timeText(st.FinishedAt),
		},
		Image: r.ImageID, Name: "/" + r.Name, RestartCount: r.RestartCount, Driver: storageDriver,
		Platform: "linux", LogPath: m.logPath(r.ID), HostConfig: &hc, Config: &cfg,
		Mounts: m.mountPoints(r), ExecIDs: nil,
		NetworkSettings: m.networkSettings(r),
	}, nil
}

func (m *Manager) networkSettings(r Record) *container.NetworkSettings {
	ns := &container.NetworkSettings{Networks: endpointSettings(r), Ports: portMap(r, m.isRunning(r.ID))}
	if m.isRunning(r.ID) {
		switch modeOf(r.HostConfig) {
		case modeNetworks, modeNone:
			ns.SandboxID, ns.SandboxKey = r.ID, m.nets.SandboxPath(r.ID)
		case modeContainer:
			ns.SandboxKey = m.nets.SandboxPath(modeTarget(r.HostConfig))
		}
	}
	return ns
}

func timeText(t time.Time) string {
	if t.IsZero() {
		return zeroTimeText
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ContainerLogs implements api.ContainerBackend (docker logs [-f]).
func (m *Manager) ContainerLogs(_ context.Context, ref string, o api.LogsOptions) (api.LogStream, error) {
	r, err := m.store.Get(ref)
	if err != nil {
		return api.LogStream{}, err
	}
	ls := api.LogStream{TTY: r.Config.Tty}
	limit := int64(-1)
	if o.Follow {
		m.mu.Lock()
		rn := m.tasks[r.ID]
		m.mu.Unlock()
		if rn != nil {
			if wake, off, stop, ok := rn.log.follow(); ok {
				limit = off
				ls.Follow, ls.Stop = tailLog(m.logPath(r.ID), off, wake, o, stop)
			}
		}
	}
	if ls.Entries, err = readLog(m.logPath(r.ID), o, limit); err != nil {
		if ls.Stop != nil {
			ls.Stop()
		}
		return api.LogStream{}, fmt.Errorf("logs for %s: %w", r.ID[:12], err)
	}
	return ls, nil
}
