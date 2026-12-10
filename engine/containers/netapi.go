package containers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/networks"
)

// The Docker network API lives here because it needs both the networks
// and the containers on them.

// NetworkCreate implements api.NetworkBackend.
func (m *Manager) NetworkCreate(_ context.Context, req network.CreateRequest) (network.CreateResponse, error) {
	n, err := m.nets.Create(req)
	if err != nil {
		return network.CreateResponse{}, err
	}
	m.emitNetwork(events.ActionCreate, n.ID, n.Name, nil)
	return network.CreateResponse{ID: n.ID}, nil
}

// NetworkInspect implements api.NetworkBackend.
func (m *Manager) NetworkInspect(_ context.Context, ref string) (network.Inspect, error) {
	n, err := m.nets.Get(ref)
	if err != nil {
		return network.Inspect{}, err
	}
	members := map[string]network.EndpointResource{}
	for _, r := range m.store.List() {
		for _, e := range r.Networks {
			if e.attached() && e.NetworkID == n.ID {
				mac, _ := parseMAC(e.MAC)
				members[r.ID] = network.EndpointResource{Name: r.Name, EndpointID: e.EndpointID, MacAddress: mac, IPv4Address: e.IP}
			}
		}
	}
	return network.Inspect{Network: toAPI(n), Containers: members}, nil
}

func toAPI(n networks.Network) network.Network {
	out := network.Network{
		Name: n.Name, ID: n.ID, Created: n.Created, Scope: "local", Driver: n.Driver, EnableIPv4: n.Driver != networks.DriverNull,
		IPAM:     network.IPAM{Driver: "default", Options: map[string]string{}, Config: []network.IPAMConfig{}},
		Internal: n.Internal, Attachable: n.Attachable, Options: nonNilMap(n.Options), Labels: nonNilMap(n.Labels),
	}
	if n.Subnet.IsValid() {
		out.IPAM.Config = []network.IPAMConfig{{Subnet: n.Subnet, Gateway: n.Gateway, IPRange: n.IPRange}}
	}
	return out
}

// NetworkList implements api.NetworkBackend.
func (m *Manager) NetworkList(_ context.Context, filters map[string][]string) ([]network.Summary, error) {
	fl, err := newNetFilter(filters)
	if err != nil {
		return nil, err
	}
	active := m.activeNetworks()
	out := []network.Summary{}
	for _, n := range m.nets.List() {
		if fl.ok(n, active[n.ID]) {
			out = append(out, network.Summary{Network: toAPI(n)})
		}
	}
	return out, nil
}

// activeNetworks counts the running members of each network.
func (m *Manager) activeNetworks() map[string]int {
	out := map[string]int{}
	for _, id := range m.attachedNetworks() {
		out[id]++
	}
	return out
}

type netFilter map[string][]string

func newNetFilter(f map[string][]string) (netFilter, error) {
	for k := range f {
		switch k {
		case "name", "id", "driver", "label", "type", "dangling", "until", "scope":
		default:
			return nil, errs.Invalid(fmt.Sprintf("invalid filter '%s'", k))
		}
	}
	return netFilter(f), nil
}

func (fl netFilter) ok(n networks.Network, members int) bool {
	until, err := untilTime(fl["until"])
	return err == nil && (until.IsZero() || n.Created.Before(until)) &&
		anyMatch(fl["name"], func(v string) bool { return strings.Contains(n.Name, v) }) &&
		anyMatch(fl["id"], func(v string) bool { return strings.HasPrefix(n.ID, v) }) &&
		anyMatch(fl["driver"], func(v string) bool { return n.Driver == v }) &&
		anyMatch(fl["scope"], func(v string) bool { return v == "local" }) &&
		anyMatch(fl["type"], func(v string) bool { return (v == "builtin") == n.Predefined() }) &&
		anyMatch(fl["dangling"], func(v string) bool { return (v == "true" || v == "1") == (members == 0 && !n.Predefined()) }) &&
		allMatch(fl["label"], func(v string) bool { return hasLabel(n.Labels, v) })
}

func untilTime(vals []string) (time.Time, error) {
	if len(vals) == 0 {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(vals[0]); err == nil {
		return time.Now().Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, vals[0]); err == nil {
		return t, nil
	}
	return time.Time{}, errs.Invalid(fmt.Sprintf("invalid until filter %q", vals[0]))
}

// NetworkRemove implements api.NetworkBackend.
func (m *Manager) NetworkRemove(_ context.Context, ref string) error {
	n, err := m.nets.Get(ref)
	if err != nil {
		return err
	}
	if err := m.nets.Remove(n); err != nil { // refuses networks with attached interfaces
		return err
	}
	m.emitNetwork(events.ActionDestroy, n.ID, n.Name, nil)
	return nil
}

// NetworkPrune implements api.NetworkBackend: user-defined networks
// without running members go.
func (m *Manager) NetworkPrune(_ context.Context, filters map[string][]string) (network.PruneReport, error) {
	for k := range filters {
		if k != "label" && k != "until" {
			return network.PruneReport{}, errs.Invalid(fmt.Sprintf("invalid filter '%s'", k))
		}
	}
	fl := netFilter(filters)
	active := m.activeNetworks()
	report := network.PruneReport{NetworksDeleted: []string{}}
	for _, n := range m.nets.List() {
		if n.Predefined() || active[n.ID] > 0 || !fl.ok(n, 0) {
			continue
		}
		if m.nets.Remove(n) == nil {
			m.emitNetwork(events.ActionDestroy, n.ID, n.Name, nil)
			report.NetworksDeleted = append(report.NetworksDeleted, n.Name)
		}
	}
	return report, nil
}

// NetworkConnect implements api.NetworkBackend.
func (m *Manager) NetworkConnect(ctx context.Context, ref string, req network.ConnectRequest) error {
	n, err := m.nets.Get(ref)
	if err != nil {
		return err
	}
	r, unlock, err := m.locked(req.Container)
	if err != nil {
		return err
	}
	defer unlock()
	return m.connect(ctx, r, n, req.EndpointConfig)
}

// NetworkDisconnect implements api.NetworkBackend.
func (m *Manager) NetworkDisconnect(ctx context.Context, ref string, req network.DisconnectRequest) error {
	n, err := m.nets.Get(ref)
	if err != nil {
		return err
	}
	r, unlock, err := m.locked(req.Container)
	if err != nil {
		return err
	}
	defer unlock()
	return m.disconnect(ctx, r, n)
}
