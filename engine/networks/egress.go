package networks

import (
	"fmt"
	"net"
	"net/http"
	"sync"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

// OptEgressAllow makes a network a sandbox network: the engine serves an
// egress proxy on its gateway (port egress.DefaultPort) that lets its
// containers reach only the hosts listed (egress.ParsePolicy's syntax;
// empty denies everything). The network must be internal, so the proxy
// is the only way out.
const OptEgressAllow = "sax.egress.allow"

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
	mu      sync.Mutex
	port    string
	logf    func(format string, args ...any)
	servers map[string]*egressServer // by network ID
}

type egressServer struct {
	srv *http.Server
	ln  net.Listener
}

func newEgressServers(port string, logf func(string, ...any)) *egressServers {
	return &egressServers{port: port, logf: logf, servers: map[string]*egressServer{}}
}

// ensure serves n's proxy on its gateway once the bridge exists; networks
// without the option get none.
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
	if err != nil {
		return fmt.Errorf("network %s egress proxy: %w", n.Name, err)
	}
	name := n.Name
	p := &egress.Proxy{Policy: pol, Clients: n.Subnet, Logf: func(format string, args ...any) {
		if e.logf != nil {
			e.logf("network %s: "+format, append([]any{name}, args...)...)
		}
	}}
	srv := egress.NewServer(p)
	go func() { _ = srv.Serve(ln) }()
	e.servers[n.ID] = &egressServer{srv: srv, ln: ln}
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

func (e *egressServers) stop(netID string) {
	e.mu.Lock()
	s := e.servers[netID]
	delete(e.servers, netID)
	e.mu.Unlock()
	if s != nil {
		_ = s.srv.Close()
	}
}

func (e *egressServers) stopAll() {
	e.mu.Lock()
	ids := make([]string, 0, len(e.servers))
	for id := range e.servers {
		ids = append(ids, id)
	}
	e.mu.Unlock()
	for _, id := range ids {
		e.stop(id)
	}
}
