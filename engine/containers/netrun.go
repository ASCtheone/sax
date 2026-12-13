package containers

import (
	"context"
	"fmt"
	"log"
	"net/netip"
	"strings"

	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/networks"
)

// setupNetwork prepares r's network before its task starts: a fresh
// sandbox joined to each network, and the /etc files. On error nothing is
// left behind.
func (m *Manager) setupNetwork(ctx context.Context, r Record) (Record, error) {
	switch modeOf(r.HostConfig) {
	case modeHost:
		return r, nil
	case modeContainer:
		t, err := m.store.Get(modeTarget(r.HostConfig))
		if err != nil {
			return r, err
		}
		if modeOf(t.HostConfig) != modeHost && !m.isRunning(t.ID) {
			return r, errs.Conflict(fmt.Sprintf("cannot join network namespace of a non running container: %s", t.ID[:12]))
		}
		return r, nil
	}
	if err := m.nets.NewSandbox(ctx, r.ID); err != nil {
		return r, fmt.Errorf("create network sandbox: %w", err)
	}
	eps := map[string]Endpoint{}
	for name, e := range r.Networks {
		eps[name] = e.detached()
	}
	for i, name := range netOrder(r) {
		if modeOf(r.HostConfig) == modeNone {
			break // loopback only
		}
		e, err := m.attach(ctx, r.ID, name, eps[name], fmt.Sprintf("eth%d", i))
		if err != nil {
			m.detachAll(r.ID, eps)
			_ = m.nets.RemoveSandbox(r.ID)
			return r, err
		}
		eps[name] = e
	}
	updated, err := m.store.Update(r.ID, func(r Record) Record { r.Networks = eps; return r })
	if err == nil {
		err = m.writeNetFiles(updated)
	}
	if err != nil {
		m.detachAll(r.ID, eps)
		_ = m.nets.RemoveSandbox(r.ID)
		return r, err
	}
	return updated, nil
}

func (m *Manager) attach(ctx context.Context, id, name string, e Endpoint, ifname string) (Endpoint, error) {
	n, err := m.nets.Get(e.NetworkID)
	if e.NetworkID == "" || errs.IsNotFound(err) { // resolve by name: created later, or recreated
		if n, err = m.nets.Get(name); err != nil {
			return e, errs.NotFound(fmt.Sprintf("network %s not found", name))
		}
		req := &network.EndpointSettings{Aliases: e.Aliases}
		if e.IPv4.IsValid() {
			req.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: e.IPv4}
		}
		if e, err = endpointFor(n, req); err != nil {
			return e, err
		}
	}
	if err != nil {
		return e, err
	}
	a, err := m.nets.Attach(ctx, id, n, ifname, e.IPv4)
	if err != nil {
		return e, err
	}
	e.IfName, e.EndpointID, e.IP, e.Gateway, e.MAC = ifname, a.EndpointID, a.IP, a.Gateway, a.MAC
	m.emitNetwork(events.ActionConnect, n.ID, n.Name, map[string]string{"container": id})
	return e, nil
}

// detachAll best-effort removes every attached interface.
func (m *Manager) detachAll(id string, eps map[string]Endpoint) {
	ctx := context.Background()
	for _, e := range eps {
		if !e.attached() {
			continue
		}
		n, err := m.nets.Get(e.NetworkID)
		if err == nil {
			if err = m.nets.Detach(ctx, id, n, e.IfName); err == nil {
				m.emitNetwork(events.ActionDisconnect, n.ID, n.Name, map[string]string{"container": id})
			}
		}
		if err != nil {
			log.Printf("container %s: detach %s: %v", id[:12], e.IfName, err)
		}
	}
}

// teardownNetwork releases r's addresses and sandbox once its task is
// gone; inspect then shows the networks without addresses, as Docker does.
func (m *Manager) teardownNetwork(id string) {
	unlock := m.netLock(id)
	defer unlock()
	m.ports.Unpublish(id)
	r, err := m.store.Get(id)
	if err != nil {
		return
	}
	if mode := modeOf(r.HostConfig); mode == modeHost || mode == modeContainer {
		return
	}
	m.detachAll(id, r.Networks)
	if err := m.nets.RemoveSandbox(id); err != nil {
		log.Printf("container %s: remove sandbox: %v", id[:12], err)
	}
	_, _ = m.store.Update(id, func(r Record) Record {
		eps := make(map[string]Endpoint, len(r.Networks))
		for name, e := range r.Networks {
			eps[name] = e.detached()
		}
		r.Networks, r.Ports = eps, nil
		return r
	})
}

// connect adds n to a container, attaching it at once when it runs.
func (m *Manager) connect(ctx context.Context, r Record, n networks.Network, s *network.EndpointSettings) error {
	unlock := m.netLock(r.ID)
	defer unlock()
	r, err := m.store.Get(r.ID) // a teardown may have changed it
	if err != nil {
		return err
	}
	switch modeOf(r.HostConfig) {
	case modeHost:
		return errs.Forbidden("container cannot be disconnected from host network or connected to host network")
	case modeNone:
		return errs.Forbidden("container cannot be connected to multiple networks with one of the networks in private (none) mode")
	case modeContainer:
		return errs.Forbidden("container sharing network namespace with another container or host cannot be connected to any other network")
	}
	if !n.Managed() {
		return errs.Forbidden(fmt.Sprintf("container cannot be connected to network %s together with other networks", n.Name))
	}
	if _, ok := r.Networks[n.Name]; ok {
		return errs.Forbidden(fmt.Sprintf("endpoint with name %s already exists in network %s", r.Name, n.Name))
	}
	e, err := endpointFor(n, s)
	if err != nil {
		return err
	}
	if m.attachable(r.ID) {
		if e, err = m.attach(ctx, r.ID, n.Name, e, freeIfName(r.Networks)); err != nil {
			return err
		}
	}
	updated, err := m.store.Update(r.ID, func(r Record) Record {
		eps := copyEndpoints(r.Networks)
		eps[n.Name] = e
		r.Networks = eps
		return r
	})
	if err != nil {
		if e.attached() {
			_ = m.nets.Detach(context.WithoutCancel(ctx), r.ID, n, e.IfName)
		}
		return err
	}
	if e.attached() {
		m.repoint(updated)
		return m.writeNetFiles(updated)
	}
	return nil
}

// disconnect removes n from a container.
func (m *Manager) disconnect(ctx context.Context, r Record, n networks.Network) error {
	unlock := m.netLock(r.ID)
	defer unlock()
	r, err := m.store.Get(r.ID)
	if err != nil {
		return err
	}
	if m.runtimes.IsVM(r.HostConfig.Runtime) && m.isRunning(r.ID) { // its VM sees interfaces only at start
		return errs.Conflict("a running container in its own VM (isolation vm) can't change networks: stop it first")
	}
	if m.runtimes.IsVM(r.HostConfig.Runtime) && m.isRunning(r.ID) { // its VM sees interfaces only at start
		return errs.Conflict("a running container in its own VM (isolation vm) can't change networks: stop it first")
	}
	if mode := modeOf(r.HostConfig); mode == modeHost || mode == modeContainer {
		return errs.Forbidden("container cannot be disconnected from host network or connected to host network")
	}
	e, ok := r.Networks[n.Name]
	if !ok {
		return errs.Forbidden(fmt.Sprintf("container %s is not connected to network %s", r.ID[:12], n.Name))
	}
	if e.attached() {
		if err := m.nets.Detach(ctx, r.ID, n, e.IfName); err != nil {
			return err
		}
	}
	updated, err := m.store.Update(r.ID, func(r Record) Record {
		eps := copyEndpoints(r.Networks)
		delete(eps, n.Name)
		r.Networks = eps
		return r
	})
	if err == nil && e.attached() {
		m.repoint(updated)
		err = m.writeNetFiles(updated) // the primary address may have gone
	}
	return err
}

func copyEndpoints(in map[string]Endpoint) map[string]Endpoint {
	out := make(map[string]Endpoint, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func freeIfName(eps map[string]Endpoint) string {
	used := map[string]bool{}
	for _, e := range eps {
		used[e.IfName] = true
	}
	for i := 0; ; i++ {
		if n := fmt.Sprintf("eth%d", i); !used[n] {
			return n
		}
	}
}

// dnsNames are the names a container answers to on a network.
func dnsNames(r Record, e Endpoint) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, n := range append(append([]string{r.Name}, e.Aliases...), r.ID[:12]) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// resolveName is the DNS server's lookup: name among the running
// containers on the networks of the asker (found by its address), the
// network the query arrived on first.
func (m *Manager) resolveName(netID string, src netip.Addr, name string) ([]netip.Addr, bool) {
	recs := m.store.List()
	nets := []string{netID}
	for _, r := range recs {
		for _, e := range r.Networks {
			if e.attached() && e.NetworkID == netID && e.IP.Addr() == src {
				for _, o := range r.Networks {
					if o.attached() && o.NetworkID != netID {
						nets = append(nets, o.NetworkID)
					}
				}
			}
		}
	}
	for _, id := range nets {
		var out []netip.Addr
		for _, r := range recs {
			for _, e := range r.Networks {
				if e.attached() && e.NetworkID == id && hasName(dnsNames(r, e), name) {
					out = append(out, e.IP.Addr())
				}
			}
		}
		if len(out) > 0 {
			return out, true
		}
	}
	return nil, false
}

func hasName(names []string, want string) bool {
	for _, n := range names {
		if strings.EqualFold(n, want) {
			return true
		}
	}
	return false
}
