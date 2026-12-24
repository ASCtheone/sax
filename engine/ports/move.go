package ports

import (
	"fmt"
	"net/netip"
)

// Move hands from's published ports to to, whose address is target: the
// listeners stay open, so no connection is refused; new connections go
// to to's container port of the same number, and those already open
// finish with from. It is a rolling update's switch.
func (p *Proxy) Move(from, to string, target netip.Addr) ([]Mapping, error) {
	if !target.IsValid() {
		return nil, fmt.Errorf("ports of %s: no address to move them to", short(to))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ps := p.byCtr[from]
	if len(ps) == 0 {
		return nil, fmt.Errorf("%s publishes no ports", short(from))
	}
	if len(p.byCtr[to]) > 0 {
		return nil, fmt.Errorf("ports of %s are already published", short(to))
	}
	out := make([]Mapping, len(ps))
	for i, d := range ps {
		d.mu.Lock()
		d.m.ContainerID = to
		d.m.Target = netip.AddrPortFrom(target, d.m.ContainerPort).String()
		out[i] = d.m
		d.mu.Unlock()
	}
	p.byCtr[to] = ps
	delete(p.byCtr, from)
	p.notifyLocked()
	return out, nil
}
