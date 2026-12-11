package containers

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/networks"
)

// Endpoint is a container's membership of one network: what was asked
// for, and what it got while running (IfName set).
type Endpoint struct {
	NetworkID string
	Aliases   []string
	IPv4      netip.Addr // requested static address
	// set while attached
	IfName     string
	EndpointID string
	IP         netip.Prefix
	Gateway    netip.Addr
	MAC        string
}

func (e Endpoint) attached() bool { return e.IfName != "" }

// detached drops what only lives while the container runs.
func (e Endpoint) detached() Endpoint {
	return Endpoint{NetworkID: e.NetworkID, Aliases: e.Aliases, IPv4: e.IPv4}
}

const containerModePrefix = "container:"

// netMode classifies a record's network mode.
type netMode int

const (
	modeNetworks  netMode = iota // bridge or user-defined networks: own sandbox
	modeNone                     // own sandbox, loopback only
	modeHost                     // the machine's network
	modeContainer                // another container's sandbox
)

func modeOf(hc container.HostConfig) netMode {
	switch m := string(hc.NetworkMode); {
	case m == networks.HostNetwork:
		return modeHost
	case m == networks.NoneNetwork:
		return modeNone
	case strings.HasPrefix(m, containerModePrefix):
		return modeContainer
	}
	return modeNetworks
}

func modeTarget(hc container.HostConfig) string {
	return strings.TrimPrefix(string(hc.NetworkMode), containerModePrefix)
}

// netConfig normalises the network mode and resolves the networks a new
// container joins, with Docker's validation.
func (m *Manager) netConfig(cfg *container.Config, hc *container.HostConfig, nc *network.NetworkingConfig) (map[string]Endpoint, error) {
	if hc.NetworkMode == "" || hc.NetworkMode == "default" {
		hc.NetworkMode = networks.DefaultBridge
	}
	var eps map[string]*network.EndpointSettings
	if nc != nil {
		eps = nc.EndpointsConfig
	}
	switch modeOf(*hc) {
	case modeHost, modeNone:
		if err := onlyPrimary(string(hc.NetworkMode), eps); err != nil {
			return nil, err
		}
		if modeOf(*hc) == modeHost && cfg.Hostname == "" {
			cfg.Hostname, _ = os.Hostname()
		}
		n, err := m.nets.Get(string(hc.NetworkMode))
		if err != nil {
			return nil, err
		}
		return map[string]Endpoint{n.Name: {NetworkID: n.ID}}, nil
	case modeContainer:
		return m.containerMode(cfg, hc, eps)
	}
	primary, err := m.nets.Get(string(hc.NetworkMode))
	switch {
	case errs.IsNotFound(err): // like Docker: checked when it starts
		primary = networks.Network{Name: string(hc.NetworkMode), Driver: networks.DriverBridge}
	case err != nil:
		return nil, err
	case !primary.Managed(): // e.g. the host network by ID
		hc.NetworkMode = container.NetworkMode(primary.Name)
		return m.netConfig(cfg, hc, nc)
	default: // endpoints are keyed by name: --network <ID> must be too
		hc.NetworkMode = container.NetworkMode(primary.Name)
	}
	out := map[string]Endpoint{}
	for ref, s := range eps {
		if ref == "default" { // the CLI's key when no --network is given
			ref = primary.Name
		}
		n, err := m.nets.Get(ref)
		if errs.IsNotFound(err) {
			out[ref] = pendingEndpoint(s)
			continue
		}
		if err != nil {
			return nil, err
		}
		if !n.Managed() {
			return nil, errs.Invalid(fmt.Sprintf("container cannot be connected to network %s together with other networks", n.Name))
		}
		if out[n.Name], err = endpointFor(n, s); err != nil {
			return nil, err
		}
	}
	if _, ok := out[primary.Name]; !ok {
		out[primary.Name] = Endpoint{NetworkID: primary.ID}
	}
	return out, nil
}

// pendingEndpoint keeps the request for a network that does not exist
// (yet): it is resolved and validated at start.
func pendingEndpoint(s *network.EndpointSettings) Endpoint {
	var e Endpoint
	if s != nil {
		e.Aliases = append([]string(nil), s.Aliases...)
		if s.IPAMConfig != nil {
			e.IPv4 = s.IPAMConfig.IPv4Address
		}
	}
	return e
}

func onlyPrimary(mode string, eps map[string]*network.EndpointSettings) error {
	for ref := range eps {
		if ref != mode {
			return errs.Invalid(fmt.Sprintf("container cannot be connected to multiple networks with one of the networks in %s mode", mode))
		}
	}
	return nil
}

func (m *Manager) containerMode(cfg *container.Config, hc *container.HostConfig, eps map[string]*network.EndpointSettings) (map[string]Endpoint, error) {
	if cfg.Hostname != "" {
		return nil, errs.Invalid("conflicting options: hostname and the network mode")
	}
	if len(eps) > 0 {
		return nil, errs.Invalid("conflicting options: container type network can't be used with other networks")
	}
	t, err := m.store.Get(modeTarget(*hc))
	if err != nil {
		return nil, err
	}
	hc.NetworkMode = container.NetworkMode(containerModePrefix + t.ID)
	cfg.Hostname = t.Config.Hostname
	return map[string]Endpoint{}, nil
}

// endpointFor validates a requested endpoint on n.
func endpointFor(n networks.Network, s *network.EndpointSettings) (Endpoint, error) {
	e := Endpoint{NetworkID: n.ID}
	if s == nil {
		return e, nil
	}
	if len(s.Aliases) > 0 && !n.DNS() {
		return e, errs.Invalid("network-scoped alias is supported only for containers in user defined networks")
	}
	e.Aliases = append([]string(nil), s.Aliases...)
	if s.IPAMConfig != nil && s.IPAMConfig.IPv4Address.IsValid() {
		ip := s.IPAMConfig.IPv4Address
		if !n.UserSubnet {
			return e, errs.Invalid("user specified IP address is supported only when connecting to networks with user configured subnets")
		}
		if !n.Subnet.Contains(ip) || ip == n.Gateway {
			return e, errs.Invalid(fmt.Sprintf("no configured subnet or ip-range contain the IP address %s", ip))
		}
		e.IPv4 = ip
	}
	return e, nil
}

// netOrder is the interface order: the primary network first (eth0),
// then the others by name.
func netOrder(r Record) []string {
	names := make([]string, 0, len(r.Networks))
	for name := range r.Networks {
		if name != string(r.HostConfig.NetworkMode) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if _, ok := r.Networks[string(r.HostConfig.NetworkMode)]; ok {
		names = append([]string{string(r.HostConfig.NetworkMode)}, names...)
	}
	return names
}

// netFiles are a container's generated /etc files.
type netFiles struct{ Hosts, Resolv, Hostname string }

func (m *Manager) filesOf(id string) netFiles {
	d := m.store.Dir(id)
	return netFiles{Hosts: filepath.Join(d, "hosts"), Resolv: filepath.Join(d, "resolv.conf"), Hostname: filepath.Join(d, "hostname")}
}

// netSpec fills the runtime spec's network fields for r.
func (m *Manager) netSpec(r Record, s *CreateSpec) {
	switch modeOf(r.HostConfig) {
	case modeHost:
		s.HostNetwork = true
		return
	case modeContainer:
		t, err := m.store.Get(modeTarget(r.HostConfig))
		if err == nil && modeOf(t.HostConfig) == modeHost {
			s.HostNetwork = true
			return
		}
		f := m.filesOf(modeTarget(r.HostConfig))
		s.NetNS, s.HostsFile, s.ResolvFile, s.HostnameFile = m.nets.SandboxPath(modeTarget(r.HostConfig)), f.Hosts, f.Resolv, f.Hostname
		return
	}
	f := m.filesOf(r.ID)
	s.NetNS, s.HostsFile, s.ResolvFile, s.HostnameFile = m.nets.SandboxPath(r.ID), f.Hosts, f.Resolv, f.Hostname
}

// writeNetFiles writes r's hosts, resolv.conf and hostname, in place so
// that running bind mounts see the change.
func (m *Manager) writeNetFiles(r Record) error {
	if mode := modeOf(r.HostConfig); mode == modeHost || mode == modeContainer {
		return nil
	}
	f := m.filesOf(r.ID)
	var primary *networks.Network
	var ip netip.Addr
	names := netOrder(r)
	if len(names) > 0 {
		e := r.Networks[names[0]]
		if n, err := m.nets.Get(e.NetworkID); err == nil {
			primary = &n
		}
		ip = e.IP.Addr()
	}
	// like dockerd, any user-defined network brings the embedded DNS, even
	// when the default bridge comes first (testcontainers connects later)
	for _, name := range names {
		if n, err := m.nets.Get(r.Networks[name].NetworkID); err == nil && n.DNS() {
			primary = &n
			break
		}
	}
	files := map[string][]byte{
		f.Hosts:    hostsFile(ip, r.Config.Hostname, r.Config.Domainname),
		f.Resolv:   m.nets.ResolvConf(primary),
		f.Hostname: []byte(r.Config.Hostname + "\n"),
	}
	for p, b := range files {
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", filepath.Base(p), err)
		}
	}
	return nil
}

func hostsFile(ip netip.Addr, hostname, domain string) []byte {
	var b strings.Builder
	b.WriteString("127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n")
	b.WriteString("fe00::\tip6-localnet\nff00::\tip6-mcastprefix\nff02::1\tip6-allnodes\nff02::2\tip6-allrouters\n")
	if ip.IsValid() {
		names := hostname
		if domain != "" {
			names = hostname + "." + domain + " " + hostname
		}
		fmt.Fprintf(&b, "%s\t%s\n", ip, names)
	}
	return []byte(b.String())
}
