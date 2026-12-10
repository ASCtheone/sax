package containers

import (
	"fmt"
	"log"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/ports"
)

const hostModePortsWarning = "Published ports are discarded when using host network mode"

// portConfig validates -p/-P for a new container and merges the image's
// exposed ports, as Docker does; it returns warnings for the client.
func portConfig(cfg *container.Config, hc *container.HostConfig, imageExposed map[string]struct{}) ([]string, error) {
	exposed := network.PortSet{}
	for p := range cfg.ExposedPorts {
		exposed[p] = struct{}{}
	}
	for s := range imageExposed {
		if p, err := network.ParsePort(s); err == nil {
			exposed[p] = struct{}{}
		}
	}
	for p := range hc.PortBindings {
		exposed[p] = struct{}{}
	}
	if len(exposed) > 0 {
		cfg.ExposedPorts = exposed
	}
	if len(hc.PortBindings) == 0 && !hc.PublishAllPorts {
		return nil, nil
	}
	switch modeOf(*hc) {
	case modeHost:
		hc.PortBindings, hc.PublishAllPorts = nil, false
		return []string{hostModePortsWarning}, nil
	case modeContainer:
		return nil, errs.Invalid("conflicting options: port publishing and the container type network mode")
	}
	for p, bs := range hc.PortBindings {
		if p.Proto() != network.TCP {
			return nil, errs.Invalid(fmt.Sprintf("publishing %s ports is not supported by sax yet (tcp only)", p.Proto()))
		}
		for _, b := range bs {
			if _, _, err := hostPortRange(b.HostPort); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

// hostPortRange parses "", "0" (both: any port), "8080" or "8000-8010".
func hostPortRange(s string) (uint16, uint16, error) {
	if s == "" {
		return 0, 0, nil
	}
	lo, hi, isRange := strings.Cut(s, "-")
	if !isRange {
		hi = lo
	}
	l, err1 := strconv.ParseUint(lo, 10, 16)
	h, err2 := strconv.ParseUint(hi, 10, 16)
	if err1 != nil || err2 != nil || h < l || (l == 0 && h != 0) {
		return 0, 0, errs.Invalid(fmt.Sprintf("invalid host port %q", s))
	}
	return uint16(l), uint16(h), nil
}

// bindings is what r publishes at start: its -p bindings, plus every
// other exposed tcp port on an ephemeral port with -P.
func bindings(r Record) []ports.Binding {
	var out []ports.Binding
	keys := make([]network.Port, 0, len(r.HostConfig.PortBindings))
	for p := range r.HostConfig.PortBindings {
		keys = append(keys, p)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Num() < keys[j].Num() })
	for _, p := range keys {
		bs := r.HostConfig.PortBindings[p]
		if len(bs) == 0 { // "-p 80" may arrive as an empty list
			bs = []network.PortBinding{{}}
		}
		for _, b := range bs {
			lo, hi, _ := hostPortRange(b.HostPort)
			ip := ""
			if b.HostIP.IsValid() && !b.HostIP.IsUnspecified() {
				ip = b.HostIP.String()
			}
			out = append(out, ports.Binding{HostIP: ip, HostPortLow: lo, HostPortHigh: hi, ContainerPort: p.Num()})
		}
	}
	if r.HostConfig.PublishAllPorts {
		var extra []network.Port
		for p := range r.Config.ExposedPorts {
			if _, bound := r.HostConfig.PortBindings[p]; !bound && p.Proto() == network.TCP {
				extra = append(extra, p)
			}
		}
		sort.Slice(extra, func(i, j int) bool { return extra[i].Num() < extra[j].Num() })
		for _, p := range extra {
			out = append(out, ports.Binding{ContainerPort: p.Num()})
		}
	}
	return out
}

// primaryIP is the address published ports forward to.
func primaryIP(r Record) netip.Addr {
	for _, name := range netOrder(r) {
		if e := r.Networks[name]; e.attached() {
			return e.IP.Addr()
		}
	}
	return netip.Addr{}
}

// publish starts r's port proxies once its network is up.
func (m *Manager) publish(r Record) (Record, error) {
	bs := bindings(r)
	if len(bs) == 0 || modeOf(r.HostConfig) != modeNetworks {
		return r, nil
	}
	ip := primaryIP(r)
	if !ip.IsValid() {
		return r, nil
	}
	ms, err := m.ports.Publish(r.ID, ip, bs)
	if err != nil {
		return r, fmt.Errorf("driver failed programming external connectivity on endpoint %s (%s): %w", r.Name, r.ID[:12], err)
	}
	updated, err := m.store.Update(r.ID, func(r Record) Record { r.Ports = ms; return r })
	if err != nil {
		m.ports.Unpublish(r.ID)
		return r, err
	}
	return updated, nil
}

// republish restores the proxies of a container that outlived an engine
// restart, on the same host ports. It clears the ports it cannot restore,
// so inspect and ps never show a port nobody serves.
func (m *Manager) republish(r Record) {
	if len(r.Ports) == 0 {
		return
	}
	if err := m.publishSame(r); err != nil {
		log.Printf("container %s: republish ports: %v", r.ID[:12], err)
		m.clearPorts(r.ID)
	}
}

// publishSame publishes r's recorded host ports again, at its current
// primary address.
func (m *Manager) publishSame(r Record) error {
	ip := primaryIP(r)
	if !ip.IsValid() {
		return fmt.Errorf("no network address")
	}
	bs := make([]ports.Binding, len(r.Ports))
	for i, p := range r.Ports {
		host := p.HostIP
		if host == "0.0.0.0" {
			host = ""
		}
		bs[i] = ports.Binding{HostIP: host, HostPortLow: p.HostPort, HostPortHigh: p.HostPort, ContainerPort: p.ContainerPort}
	}
	ms, err := m.ports.Publish(r.ID, ip, bs)
	if err != nil {
		return err
	}
	if _, err := m.store.Update(r.ID, func(r Record) Record { r.Ports = ms; return r }); err != nil {
		m.ports.Unpublish(r.ID)
		return err
	}
	return nil
}

// repoint follows a running container's network change (connect or
// disconnect, under its netLock): its ports move to the new primary
// address, or go when it has none, so a released address is never
// served.
func (m *Manager) repoint(r Record) {
	if !m.attachable(r.ID) || len(bindings(r)) == 0 {
		return
	}
	m.ports.Unpublish(r.ID)
	var err error
	switch {
	case !primaryIP(r).IsValid():
		m.clearPorts(r.ID)
		return
	case len(r.Ports) > 0:
		err = m.publishSame(r)
	default:
		_, err = m.publish(r)
	}
	if err != nil {
		log.Printf("container %s: move ports: %v", r.ID[:12], err)
		m.clearPorts(r.ID)
	}
}

func (m *Manager) clearPorts(id string) {
	_, _ = m.store.Update(id, func(r Record) Record { r.Ports = nil; return r })
}

// portMap is inspect's NetworkSettings.Ports: while running, every
// exposed port with its host bindings; empty when stopped, as in Docker.
func portMap(r Record, running bool) network.PortMap {
	out := network.PortMap{}
	if !running {
		return out
	}
	for p := range r.Config.ExposedPorts {
		out[p] = nil
	}
	for _, m := range r.Ports {
		p, ok := network.PortFrom(m.ContainerPort, network.IPProtocol(m.Proto))
		if !ok {
			continue
		}
		ip, _ := netip.ParseAddr(m.HostIP)
		out[p] = append(out[p], network.PortBinding{HostIP: ip, HostPort: strconv.Itoa(int(m.HostPort))})
	}
	return out
}

// portSummary is the PORTS column of docker ps: empty when stopped.
func portSummary(r Record, running bool) []container.PortSummary {
	out := []container.PortSummary{}
	if !running {
		return out
	}
	published := map[network.Port]bool{}
	for _, m := range r.Ports {
		ip, _ := netip.ParseAddr(m.HostIP)
		out = append(out, container.PortSummary{IP: ip, PrivatePort: m.ContainerPort, PublicPort: m.HostPort, Type: m.Proto})
		if p, ok := network.PortFrom(m.ContainerPort, network.IPProtocol(m.Proto)); ok {
			published[p] = true
		}
	}
	for p := range r.Config.ExposedPorts {
		if !published[p] {
			out = append(out, container.PortSummary{PrivatePort: p.Num(), Type: string(p.Proto())})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PrivatePort != out[j].PrivatePort {
			return out[i].PrivatePort < out[j].PrivatePort
		}
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].PublicPort < out[j].PublicPort
	})
	return out
}
