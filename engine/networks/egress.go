package networks

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"syscall"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

const (
	// OptEgressAllow makes a network a sandbox network: the engine serves
	// an egress proxy on its gateway that lets its containers reach only
	// the hosts listed (egress.ParsePolicy's syntax; empty denies
	// everything), and a firewall keeps them from everything else on the
	// host. The network must be internal, so the proxy is the only way out.
	OptEgressAllow = "sax.egress.allow"
	// OptEgressPort is set by the engine on sandbox networks: the
	// proxy's port on the gateway.
	OptEgressPort = "sax.egress.port"
)

// checkEgress validates a create request's egress options.
func checkEgress(options map[string]string, internal bool) error {
	spec, ok := options[OptEgressAllow]
	if !ok {
		return nil
	}
	if !internal {
		return errs.Invalid(OptEgressAllow + " needs an internal network (--internal): otherwise containers bypass the proxy")
	}
	if _, err := egress.ParsePolicy(spec); err != nil {
		return errs.Invalid(err.Error())
	}
	return nil
}

// egressServers runs one proxy per sandbox network.
type egressServers struct {
	mu        sync.Mutex
	port      string
	dnsPort   string
	fw        Firewall
	hostAddrs func() []netip.Prefix
	logf      func(format string, args ...any)
	servers   map[string]*egressServer // by network ID

	// credentials (memory only), CAs and their files, by network ID
	creds         map[string]*egress.Credentials
	logs          map[string]*decisionLog // proxy decisions, kept across proxy restarts
	cas           map[string]*egress.CA
	caDir         string
	systemRoots   func() []byte
	upstreamRoots *x509.CertPool // nil: the system's
}

type egressServer struct {
	srv   *http.Server
	proxy *egress.Proxy
	ln    net.Listener
	rules SandboxRules
}

func newEgressServers(port, dnsPort string, fw Firewall, hostAddrs func() []netip.Prefix, logf func(string, ...any)) *egressServers {
	return &egressServers{port: port, dnsPort: dnsPort, fw: fw, hostAddrs: hostAddrs, logf: logf,
		servers: map[string]*egressServer{}, creds: map[string]*egress.Credentials{}, logs: map[string]*decisionLog{}, cas: map[string]*egress.CA{},
		systemRoots: func() []byte { return readFirst(systemRootFiles) }}
}

// ensure walls n off and serves its proxy on its gateway once the bridge
// exists; networks without the option get neither.
func (e *egressServers) ensure(n Network) error {
	spec, ok := n.Options[OptEgressAllow]
	if !ok {
		return nil
	}
	pol, err := egress.ParsePolicy(spec)
	if err != nil {
		return fmt.Errorf("network %s: %w", n.Name, err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.servers[n.ID]; ok {
		return nil
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(n.Gateway.String(), e.port))
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("network %s egress proxy: port %s on %s is taken by another service (start sax-engine with --egress-port): %w", n.Name, e.port, n.Gateway, err)
	}
	if err != nil {
		return fmt.Errorf("network %s egress proxy: %w", n.Name, err)
	}
	rules := SandboxRules{Bridge: n.Bridge, Gateway: n.Gateway,
		ProxyPort: strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), DNSPort: e.dnsPort}
	if err := e.fw.Isolate(rules); err != nil {
		ln.Close()
		return fmt.Errorf("network %s: %w", n.Name, err)
	}
	name := n.Name
	p := &egress.Proxy{Policy: pol, Clients: n.Subnet, Deny: e.hostAddrs(), Logf: func(format string, args ...any) {
		if e.logf != nil {
			e.logf("network %s: "+format, append([]any{name}, args...)...)
		}
	}}
	p.UpstreamRoots = e.upstreamRoots
	p.OnDecision = e.logForLocked(n.ID).add
	c, err := e.credsFor(n)
	if err != nil {
		ln.Close()
		_ = e.fw.Release(rules)
		return fmt.Errorf("network %s: %w", n.Name, err)
	}
	if c != nil {
		p.SetCredentials(c)
	}
	srv := egress.NewServer(p)
	go func() { _ = srv.Serve(egress.LimitListener(ln, egress.MaxConns)) }()
	e.servers[n.ID] = &egressServer{srv: srv, proxy: p, ln: ln, rules: rules}
	return nil
}

// addr is where n's proxy listens ("" if it has none).
func (e *egressServers) addr(netID string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, ok := e.servers[netID]; ok {
		return s.ln.Addr().String()
	}
	return ""
}

// stop ends a network's proxy and its tunnels; release also removes its
// firewall rules (the network goes). Without release the rules stay, so
// containers outliving the engine stay walled off.
func (e *egressServers) stop(netID string, release bool) error {
	e.mu.Lock()
	s := e.servers[netID]
	delete(e.servers, netID)
	e.mu.Unlock()
	if s == nil {
		return nil
	}
	_ = s.srv.Close()
	s.proxy.Close()
	if release {
		return e.fw.Release(s.rules)
	}
	return nil
}

// release stops n's proxy and removes its firewall rules, also when no
// proxy runs (the engine restarted since a container last joined).
func (e *egressServers) release(n Network) error {
	if _, ok := n.Options[OptEgressAllow]; !ok {
		return nil
	}
	e.mu.Lock()
	_, running := e.servers[n.ID]
	e.mu.Unlock()
	defer e.forget(n.ID)
	if running {
		return e.stop(n.ID, true)
	}
	return e.fw.Release(SandboxRules{Bridge: n.Bridge, Gateway: n.Gateway, ProxyPort: e.port, DNSPort: e.dnsPort})
}

func (e *egressServers) stopAll() {
	e.mu.Lock()
	ids := make([]string, 0, len(e.servers))
	for id := range e.servers {
		ids = append(ids, id)
	}
	e.mu.Unlock()
	for _, id := range ids {
		_ = e.stop(id, false)
	}
}
