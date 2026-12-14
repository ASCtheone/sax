package networks

import (
	"fmt"
	"net"
	"strconv"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

// SetEgressPolicy replaces sandbox network ref's allow-list (egress
// rules, comma separated) and returns it as stored. The network's
// credential hosts stay on it. The proxy applies it to new connections
// at once; tunnels already open keep going.
func (m *Manager) SetEgressPolicy(ref, spec string) (string, error) {
	n, err := m.sandboxNet(ref)
	if err != nil {
		return "", err
	}
	l := m.lock(n.ID) // exclusive: an Attach starting the proxy reads the list after this stored it
	l.Lock()
	defer l.Unlock()
	if n, err = m.sandboxNet(n.ID); err != nil {
		return "", err
	}
	pol, err := egress.ParsePolicy(spec)
	if err != nil {
		return "", errs.Invalid(err.Error())
	}
	for _, t := range credTargetsOf(n) {
		h, ps, _ := net.SplitHostPort(t)
		port, _ := strconv.Atoi(ps)
		if !pol.AllowsHost(h, port) {
			if pol, err = egress.ParsePolicy(joinRules(pol.String(), t)); err != nil {
				return "", errs.Invalid(err.Error())
			}
		}
	}
	n.Options = copyMap(n.Options)
	n.Options[OptEgressAllow] = pol.String()
	if err := m.store.Update(n); err != nil {
		return "", fmt.Errorf("network %s: %w", n.Name, err)
	}
	m.egr.setPolicy(n.ID, pol)
	return pol.String(), nil
}

func joinRules(a, b string) string {
	if a == "" {
		return b
	}
	return a + "," + b
}

// setPolicy hands pol to netID's running proxy, if any.
func (e *egressServers) setPolicy(netID string, pol egress.Policy) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, ok := e.servers[netID]; ok {
		s.proxy.SetPolicy(pol)
	}
}
