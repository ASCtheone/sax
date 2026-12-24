package containers

import (
	"context"
	"fmt"
	"maps"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/ports"
)

// TakeoverPorts moves old's published ports to ref, both running: the
// host listeners never close, so a rolling update switches new
// connections to ref without refusing any, while old's open ones finish.
// ref inherits old's port bindings (it publishes them on its next start);
// old loses them.
func (m *Manager) TakeoverPorts(_ context.Context, ref, oldRef string) ([]ports.Mapping, error) {
	nr, err := m.store.Get(ref)
	if err != nil {
		return nil, err
	}
	or, err := m.store.Get(oldRef)
	if err != nil {
		return nil, err
	}
	if nr.ID == or.ID {
		return nil, errs.Invalid("a container cannot take over its own ports")
	}
	unlock := m.netLocks(nr.ID, or.ID)
	defer unlock()
	if nr, err = m.store.Get(nr.ID); err != nil { // a teardown may have changed them
		return nil, err
	}
	if or, err = m.store.Get(or.ID); err != nil {
		return nil, err
	}
	if err := m.canTakeover(nr, or); err != nil {
		return nil, err
	}
	ms, err := m.ports.Move(or.ID, nr.ID, primaryIP(nr))
	if err != nil {
		return nil, errs.Conflict(err.Error())
	}
	if _, err := m.store.Update(nr.ID, func(r Record) Record {
		r.Ports = ms
		r.HostConfig.PortBindings = maps.Clone(or.HostConfig.PortBindings)
		r.HostConfig.PublishAllPorts = or.HostConfig.PublishAllPorts
		return r
	}); err != nil {
		_, _ = m.ports.Move(nr.ID, or.ID, primaryIP(or)) // put them back
		return nil, err
	}
	_, _ = m.store.Update(or.ID, func(r Record) Record {
		r.Ports, r.HostConfig.PortBindings, r.HostConfig.PublishAllPorts = nil, nil, false
		return r
	})
	return ms, nil
}

// canTakeover checks that nr can serve or's ports now.
func (m *Manager) canTakeover(nr, or Record) error {
	if !m.attachable(nr.ID) {
		return errs.Conflict(fmt.Sprintf("container %s is not running", nr.Name))
	}
	if !m.attachable(or.ID) {
		return errs.Conflict(fmt.Sprintf("container %s is not running", or.Name))
	}
	if len(or.Ports) == 0 {
		return errs.Conflict(fmt.Sprintf("container %s publishes no ports", or.Name))
	}
	if len(nr.Ports) > 0 {
		return errs.Conflict(fmt.Sprintf("container %s already publishes ports", nr.Name))
	}
	if modeOf(nr.HostConfig) != modeNetworks || !primaryIP(nr).IsValid() {
		return errs.Conflict(fmt.Sprintf("container %s has no network address to forward to", nr.Name))
	}
	return nil
}

// netLocks takes two containers' network locks in a fixed order.
func (m *Manager) netLocks(a, b string) func() {
	if b < a {
		a, b = b, a
	}
	ua := m.netLock(a)
	ub := m.netLock(b)
	return func() { ub(); ua() }
}
