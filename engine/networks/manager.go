package networks

import (
	"context"
	"crypto/x509"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

// NetNS creates and removes pinned network namespaces.
type NetNS interface {
	Create(path string) error
	Remove(path string) error
}

// Options configures a Manager; zero plumbing fields mean production
// defaults (libcni, real namespaces, port 53).
type Options struct {
	Dir      string // network records
	NetNSDir string // pinned namespaces, on tmpfs
	CNIDir   string // IPAM leases and result cache, on tmpfs
	BinDir   string // CNI plugins
	CNI      CNI
	NS       NetNS
	// HostResolvConf is the host's resolv.conf: upstream DNS and the
	// base of containers' resolv.conf.
	HostResolvConf []byte
	HostPrefixes   func() []netip.Prefix
	DNSPort        string
	EgressPort     string                           // sandbox networks' egress proxy
	Logf           func(format string, args ...any) // egress proxy decisions
	Firewall       Firewall                         // walls sandbox networks off; nil: iptables
	HostAddrs      func() []netip.Prefix            // the host's own addresses; nil: its interfaces
	UpstreamRoots  *x509.CertPool                   // verify credential hosts; nil: the system's roots
	DefaultBridge  string                           // interface name of the default bridge
	Now            func() time.Time
	DeleteLink     func(name string) error
}

// Manager owns Docker networks and joins containers to them.
type Manager struct {
	o     Options
	store *Store
	dns   *dnsServer
	egr   *egressServers
	mu    sync.Mutex // serialises create (name and subnet checks)

	lmu     sync.Mutex
	locks   map[string]*sync.RWMutex // per network: attach (read) vs remove (write)
	members map[string]int           // attached interfaces per network
}

// Attachment is a container interface on a network.
type Attachment struct {
	EndpointID string
	IP         netip.Prefix
	Gateway    netip.Addr
	MAC        string
}

// New opens the store and creates the predefined networks on first run.
func New(o Options) (*Manager, error) {
	if o.CNI == nil {
		o.CNI = NewLibCNI(o.BinDir, filepath.Join(o.CNIDir, "cache"))
	}
	if o.NS == nil {
		o.NS = HostNetNS{}
	}
	if o.HostPrefixes == nil {
		o.HostPrefixes = HostPrefixes
	}
	if o.DNSPort == "" {
		o.DNSPort = "53"
	}
	if o.Firewall == nil {
		o.Firewall = IPTables{}
	}
	if o.HostAddrs == nil {
		o.HostAddrs = hostAddrs
	}
	if o.EgressPort == "" {
		o.EgressPort = egress.DefaultPort
	}
	if o.DefaultBridge == "" {
		o.DefaultBridge = "sax0"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.DeleteLink == nil {
		o.DeleteLink = deleteLink
	}
	st, err := OpenStore(o.Dir)
	if err != nil {
		return nil, err
	}
	d := newDNSServer(Upstreams(o.HostResolvConf), o.DNSPort)
	d.search = searchDomains(o.HostResolvConf)
	m := &Manager{o: o, store: st, dns: d, egr: newEgressServers(o.EgressPort, o.DNSPort, o.Firewall, o.HostAddrs, o.Logf),
		locks: map[string]*sync.RWMutex{}, members: map[string]int{}}
	m.egr.caDir = filepath.Join(o.Dir, "egress")
	m.egr.upstreamRoots = o.UpstreamRoots
	if err := m.predefined(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) predefined() error {
	for _, p := range []Network{{Name: HostNetwork, Driver: DriverHost}, {Name: NoneNetwork, Driver: DriverNull}} {
		if _, err := m.store.Get(p.Name); errs.IsNotFound(err) {
			p.ID, p.Created = newID(), m.o.Now().UTC()
			if err := m.store.Add(p); err != nil {
				return err
			}
		}
	}
	if _, err := m.store.Get(DefaultBridge); !errs.IsNotFound(err) {
		return nil
	}
	_, err := m.create(network.CreateRequest{Name: DefaultBridge, Driver: DriverBridge,
		Options: map[string]string{"com.docker.network.bridge.name": m.o.DefaultBridge,
			"com.docker.network.bridge.default_bridge": "true"}})
	return err
}

// SetResolver installs the container name lookup for the DNS server.
func (m *Manager) SetResolver(r Resolver) { m.dns.setResolver(r) }

// Close stops the DNS servers and egress proxies.
func (m *Manager) Close() {
	m.dns.stopAll()
	m.egr.stopAll()
}

// EgressAddr is where a sandbox network's egress proxy listens, once a
// container joined it ("" otherwise).
func (m *Manager) EgressAddr(netID string) string { return m.egr.addr(netID) }

// Get resolves a network by ID, name or ID prefix.
func (m *Manager) Get(ref string) (Network, error) { return m.store.Get(ref) }

// List returns every network sorted by name.
func (m *Manager) List() []Network { return m.store.List() }

// Create adds a bridge network (the only driver so far).
func (m *Manager) Create(req network.CreateRequest) (Network, error) {
	if req.Name == "" {
		return Network{}, errs.Invalid("network name is required")
	}
	if req.Name == DefaultBridge || req.Name == HostNetwork || req.Name == NoneNetwork {
		return Network{}, errs.Forbidden(fmt.Sprintf("%s is a pre-defined network and cannot be created", req.Name))
	}
	return m.create(req)
}

func (m *Manager) create(req network.CreateRequest) (Network, error) {
	if err := checkCreate(req); err != nil {
		return Network{}, err
	}
	if err := checkEgress(req.Options, req.Internal); err != nil {
		return Network{}, err
	}
	if err := checkCreds(req.Options); err != nil {
		return Network{}, err
	}
	if err := checkBridgeOptions(req.Options); err != nil {
		return Network{}, err
	}
	subnet, gw, rng, user, err := ipamConfig(req.IPAM)
	if err != nil {
		return Network{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.store.Get(req.Name); err == nil {
		return Network{}, errs.Conflict(fmt.Sprintf("network with name %s already exists", req.Name))
	}
	used := m.o.HostPrefixes()
	for _, n := range m.store.List() {
		if n.Subnet.IsValid() {
			used = append(used, n.Subnet)
		}
	}
	if user {
		if overlapsAny(subnet, used) {
			return Network{}, errs.Forbidden("invalid pool request: Pool overlaps with other one on this address space")
		}
	} else {
		if subnet, err = pickSubnet(used); err != nil {
			return Network{}, err
		}
		gw = subnet.Addr().Next()
	}
	n := Network{
		ID: newID(), Name: req.Name, Driver: DriverBridge, Created: m.o.Now().UTC(),
		Subnet: subnet, Gateway: gw, IPRange: rng, UserSubnet: user, Internal: req.Internal,
		Attachable: req.Attachable, Labels: copyMap(req.Labels), Options: copyMap(req.Options),
	}
	if _, ok := n.Options[OptEgressAllow]; ok { // where clients find the proxy
		n.Options[OptEgressPort] = m.o.EgressPort
	}
	n.Bridge = n.Options["com.docker.network.bridge.name"]
	if n.Bridge == "" {
		n.Bridge = "br-" + n.ID[:12]
	}
	if err := m.store.Add(n); err != nil {
		return Network{}, err
	}
	return n, nil
}

func checkCreate(req network.CreateRequest) error {
	if !nameOK(req.Name) {
		return errs.Invalid(fmt.Sprintf("invalid network name %q: only [a-zA-Z0-9][a-zA-Z0-9_.-] are allowed", req.Name))
	}
	if req.Driver != "" && req.Driver != DriverBridge {
		return errs.NotFound(fmt.Sprintf("plugin %q not found", req.Driver))
	}
	if req.Scope != "" && req.Scope != "local" {
		return errs.Invalid(fmt.Sprintf("scope %q is not supported: only local networks exist", req.Scope))
	}
	if req.EnableIPv6 != nil && *req.EnableIPv6 {
		return errs.Invalid("IPv6 networks are not supported yet")
	}
	if req.EnableIPv4 != nil && !*req.EnableIPv4 {
		return errs.Invalid("IPv4 cannot be disabled")
	}
	if req.Ingress || req.ConfigOnly || req.ConfigFrom != nil {
		return errs.Invalid("swarm and config-only networks are not supported")
	}
	return nil
}

func nameOK(n string) bool {
	if n == "" {
		return false
	}
	for i, c := range n {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || !strings.ContainsRune("_.-", c)) {
			return false
		}
	}
	return true
}

func copyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (m *Manager) lock(netID string) *sync.RWMutex {
	m.lmu.Lock()
	defer m.lmu.Unlock()
	l, ok := m.locks[netID]
	if !ok {
		l = &sync.RWMutex{}
		m.locks[netID] = l
	}
	return l
}

func (m *Manager) addMembers(netID string, d int) {
	m.lmu.Lock()
	defer m.lmu.Unlock()
	if m.members[netID] += d; m.members[netID] <= 0 {
		delete(m.members, netID)
	}
}

// Members is the number of interfaces attached to a network.
func (m *Manager) Members(netID string) int {
	m.lmu.Lock()
	defer m.lmu.Unlock()
	return m.members[netID]
}

// Remove deletes a user-defined network that has no attached interface.
// It excludes concurrent attaches, so a network cannot vanish under one.
func (m *Manager) Remove(n Network) error {
	if n.Predefined() {
		return errs.Forbidden(fmt.Sprintf("%s is a pre-defined network and cannot be removed", n.Name))
	}
	l := m.lock(n.ID)
	l.Lock()
	defer l.Unlock()
	if m.Members(n.ID) > 0 {
		return errs.Forbidden(fmt.Sprintf("error while removing network: network %s id %s has active endpoints", n.Name, n.ID))
	}
	m.dns.stop(n.ID)
	if err := m.egr.release(n); err != nil && m.o.Logf != nil {
		m.o.Logf("remove network %s: %v", n.Name, err)
	}
	if err := m.o.DeleteLink(n.Bridge); err != nil {
		return fmt.Errorf("remove network %s: %w", n.Name, err)
	}
	return m.store.Remove(n.ID)
}

// SandboxPath is where a container's network namespace is pinned.
func (m *Manager) SandboxPath(containerID string) string {
	return filepath.Join(m.o.NetNSDir, containerID)
}

// NewSandbox creates a container's namespace with loopback up.
func (m *Manager) NewSandbox(ctx context.Context, containerID string) error {
	path := m.SandboxPath(containerID)
	if err := m.o.NS.Create(path); err != nil {
		return err
	}
	if _, err := m.o.CNI.Add(ctx, loopbackConf, RuntimeConf{ContainerID: containerID, NetNS: path, IfName: "lo"}); err != nil {
		_ = m.o.NS.Remove(path)
		return err
	}
	return nil
}

// RemoveSandbox deletes a container's namespace.
func (m *Manager) RemoveSandbox(containerID string) error {
	return m.o.NS.Remove(m.SandboxPath(containerID))
}

// Attach joins a container's sandbox to n as ifname, optionally with a
// static address.
func (m *Manager) Attach(ctx context.Context, containerID string, n Network, ifname string, ip netip.Addr) (Attachment, error) {
	if !n.Managed() {
		return Attachment{}, errs.Invalid(fmt.Sprintf("network %s cannot be attached", n.Name))
	}
	l := m.lock(n.ID)
	l.RLock()
	defer l.RUnlock()
	cur, err := m.store.Get(n.ID)
	if err != nil { // removed meanwhile
		return Attachment{}, errs.NotFound(fmt.Sprintf("network %s not found", n.Name))
	}
	n = cur // the stored record: its allow-list may have changed since n was read
	rc := RuntimeConf{ContainerID: containerID, NetNS: m.SandboxPath(containerID), IfName: ifname}
	if ip.IsValid() {
		rc.IP = netip.PrefixFrom(ip, n.Subnet.Bits())
	}
	conf := confList(n, m.ipamDir(), ip.IsValid())
	res, err := m.o.CNI.Add(ctx, conf, rc)
	if err != nil {
		// libcni does not undo the plugins that succeeded: release the
		// lease and veth, or the next attempt is a duplicate allocation
		_ = m.o.CNI.Del(context.WithoutCancel(ctx), conf, rc)
		return Attachment{}, fmt.Errorf("attach to network %s: %w", n.Name, err)
	}
	m.addMembers(n.ID, 1)
	if n.DNS() {
		_ = m.dns.ensure(n) // best effort: names stay unresolvable if it fails
	}
	if err := m.egr.ensure(n); err != nil {
		// without its proxy a sandbox has no way out at all: fail closed,
		// and say why
		_ = m.o.CNI.Del(context.WithoutCancel(ctx), conf, rc)
		m.addMembers(n.ID, -1)
		return Attachment{}, fmt.Errorf("attach to network %s: %w", n.Name, err)
	}
	return Attachment{EndpointID: newID(), IP: res.IP, Gateway: res.Gateway, MAC: res.MAC}, nil
}

// Detach removes a container's interface from n. The interface counts as
// gone even when CNI fails: its sandbox goes with the container anyway.
func (m *Manager) Detach(ctx context.Context, containerID string, n Network, ifname string) error {
	defer m.addMembers(n.ID, -1)
	rc := RuntimeConf{ContainerID: containerID, NetNS: m.SandboxPath(containerID), IfName: ifname}
	return m.o.CNI.Del(ctx, confList(n, m.ipamDir(), false), rc)
}

func (m *Manager) ipamDir() string { return filepath.Join(m.o.CNIDir, "ipam") }

// Adopt counts the interfaces of containers that outlived an engine
// restart (one network ID per interface) and serves DNS for them.
func (m *Manager) Adopt(ids []string) {
	for _, id := range ids {
		m.addMembers(id, 1)
		if n, err := m.store.Get(id); err == nil && n.DNS() {
			_ = m.dns.ensure(n)
			if err := m.egr.ensure(n); err != nil && m.o.Logf != nil {
				m.o.Logf("adopt network %s: %v", n.Name, err)
			}
		}
	}
}

// ResolvConf is the resolv.conf of a container whose first network is n
// (nil: no network, as for --network none): the embedded DNS on
// user-defined networks, else the host's resolvers.
func (m *Manager) ResolvConf(n *Network) []byte {
	var b strings.Builder
	if n != nil && n.DNS() {
		fmt.Fprintf(&b, "nameserver %s\n", n.Gateway)
		for _, s := range searchLines(m.o.HostResolvConf) {
			b.WriteString(s + "\n")
		}
		b.WriteString("options ndots:0\n")
		return []byte(b.String())
	}
	ns := nameservers(m.o.HostResolvConf)
	if len(ns) == 0 {
		ns = []string{"8.8.8.8", "8.8.4.4"} // Docker's fallback
	}
	for _, s := range ns {
		fmt.Fprintf(&b, "nameserver %s\n", s)
	}
	for _, s := range searchLines(m.o.HostResolvConf) {
		b.WriteString(s + "\n")
	}
	return []byte(b.String())
}
