package networks

import (
	"fmt"
	"sync"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

const (
	// maxDecisions is how many of a sandbox network's proxy decisions the
	// engine keeps (in memory).
	maxDecisions = 1000
	// watchBuffer is a follower's backlog; a follower that falls further
	// behind misses decisions rather than slow the proxy.
	watchBuffer = 256
)

// decisionLog is a network's recent proxy decisions and their followers.
type decisionLog struct {
	mu   sync.Mutex
	ring []egress.Decision
	next int // where the next one goes, once the ring is full
	subs map[chan egress.Decision]struct{}
	done bool // the network is gone: followers' channels are closed
}

func newDecisionLog() *decisionLog {
	return &decisionLog{subs: map[chan egress.Decision]struct{}{}}
}

func (l *decisionLog) add(d egress.Decision) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.ring) < maxDecisions {
		l.ring = append(l.ring, d)
	} else {
		l.ring[l.next] = d
		l.next = (l.next + 1) % maxDecisions
	}
	for ch := range l.subs {
		select {
		case ch <- d:
		default:
		}
	}
}

// tail is the last n decisions, oldest first (0: all kept).
func (l *decisionLog) tail(n int) []egress.Decision {
	l.mu.Lock()
	defer l.mu.Unlock()
	all := append(append([]egress.Decision(nil), l.ring[l.next:]...), l.ring[:l.next]...)
	if n > 0 && n < len(all) {
		all = all[len(all)-n:]
	}
	return all
}

// watch follows new decisions until stop, or until the network goes
// (the channel closes).
func (l *decisionLog) watch() (<-chan egress.Decision, func()) {
	ch := make(chan egress.Decision, watchBuffer)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done {
		close(ch)
		return ch, func() {}
	}
	l.subs[ch] = struct{}{}
	return ch, func() {
		l.mu.Lock()
		delete(l.subs, ch)
		l.mu.Unlock()
	}
}

// close ends every follower: the network is gone. add sends under the
// same lock, so nothing sends on a closed channel.
func (l *decisionLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.done = true
	for ch := range l.subs {
		close(ch)
		delete(l.subs, ch)
	}
}

// logFor is netID's decision log, made on first use.
func (e *egressServers) logFor(netID string) *decisionLog {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.logForLocked(netID)
}

func (e *egressServers) logForLocked(netID string) *decisionLog {
	l, ok := e.logs[netID]
	if !ok {
		l = newDecisionLog()
		e.logs[netID] = l
	}
	return l
}

// sandboxNet resolves ref to a sandbox network.
func (m *Manager) sandboxNet(ref string) (Network, error) {
	n, err := m.store.Get(ref)
	if err != nil {
		return Network{}, err
	}
	if _, ok := n.Options[OptEgressAllow]; !ok {
		return Network{}, errs.Invalid(fmt.Sprintf("network %s is not a sandbox network (%s)", n.Name, OptEgressAllow))
	}
	return n, nil
}

// EgressLog is the last tail decisions (0: all kept) of sandbox network
// ref's proxy, oldest first. The engine keeps them in memory.
func (m *Manager) EgressLog(ref string, tail int) ([]egress.Decision, error) {
	n, err := m.sandboxNet(ref)
	if err != nil {
		return nil, err
	}
	return m.egr.logFor(n.ID).tail(tail), nil
}

// WatchEgress follows sandbox network ref's proxy decisions until stop.
func (m *Manager) WatchEgress(ref string) (<-chan egress.Decision, func(), error) {
	n, err := m.sandboxNet(ref)
	if err != nil {
		return nil, nil, err
	}
	ch, stop := m.egr.logFor(n.ID).watch()
	if _, err := m.store.Get(n.ID); err != nil { // removed meanwhile: don't leave a log behind
		stop()
		m.egr.forget(n.ID)
		return nil, nil, err
	}
	return ch, stop, nil
}
