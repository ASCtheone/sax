package apiserver

import (
	"sync"
	"time"
)

// usagePoint is a sample of a node's or container's usage: CPU time so
// far in core-seconds, the memory working set, and when.
type usagePoint struct {
	cpu float64
	mem uint64
	at  time.Time
}

// usagePair is the last two samples, whose difference is a CPU rate.
type usagePair struct {
	prev, last usagePoint
	hasPrev    bool
}

// next is the pair after sample p. A sample no newer than the last (an
// agent's cached one) changes nothing; a counter that went back (the
// container restarted) starts over.
func (u usagePair) next(p usagePoint) usagePair {
	switch {
	case u.last.at.IsZero():
		return usagePair{last: p}
	case !p.at.After(u.last.at):
		return u
	case p.cpu < u.last.cpu:
		return usagePair{last: p}
	}
	return usagePair{prev: u.last, last: p, hasPrev: true}
}

// usageRate is a usage over a window: CPU in cores, the last memory
// working set, at the window's end.
type usageRate struct {
	cores  float64
	mem    uint64
	at     time.Time
	window time.Duration
}

// rate is the pair's usage, if it has two samples.
func (u usagePair) rate() (usageRate, bool) {
	w := u.last.at.Sub(u.prev.at)
	if !u.hasPrev || w <= 0 {
		return usageRate{}, false
	}
	return usageRate{cores: (u.last.cpu - u.prev.cpu) / w.Seconds(), mem: u.last.mem, at: u.last.at, window: w}, true
}

// podKey is a pod's namespace and name.
type podKey struct{ ns, name string }

// nodeUsage is what a node's agent last gave: its own usage and its pods'
// containers'.
type nodeUsage struct {
	node usagePair
	pods map[podKey]map[string]usagePair
	seen time.Time // when it was scraped, by the server's clock
}

// scrape is one agent's figures, parsed.
type scrape struct {
	node       *usagePoint
	containers map[podKey]map[string]usagePoint
}

// metricsStore keeps the last two samples of every node and container,
// in memory, as metrics-server does.
type metricsStore struct {
	mu    sync.Mutex
	nodes map[string]*nodeUsage
	// asked is when the metrics API was last asked, for a follower
	asked time.Time
	// failing is each node's last scrape error, logged once
	failing map[string]string
}

// newFailure records node's scrape error (nil: it worked), and is
// whether it is a new one, to log.
func (m *metricsStore) newFailure(node string, err error) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if m.failing == nil {
		m.failing = map[string]string{}
	}
	changed := m.failing[node] != msg
	m.failing[node] = msg
	return changed && err != nil
}

// record adds node's scrape, taken at now: containers it no longer has
// are dropped.
func (m *metricsStore) record(node string, sc scrape, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nodes == nil {
		m.nodes = map[string]*nodeUsage{}
	}
	old := m.nodes[node]
	if old == nil {
		old = &nodeUsage{}
	}
	nu := &nodeUsage{node: old.node, pods: map[podKey]map[string]usagePair{}, seen: now}
	if sc.node != nil {
		nu.node = old.node.next(*sc.node)
	}
	for pod, ctrs := range sc.containers {
		nu.pods[pod] = map[string]usagePair{}
		for name, p := range ctrs {
			nu.pods[pod][name] = old.pods[pod][name].next(p)
		}
	}
	m.nodes[node] = nu
}

// keepNodes drops the nodes not in names.
func (m *metricsStore) keepNodes(names map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for n := range m.nodes {
		if !names[n] {
			delete(m.nodes, n)
		}
	}
}

// nodeRate is a node's usage, if it was scraped after since.
func (m *metricsStore) nodeRate(node string, since time.Time) (usageRate, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	nu := m.nodes[node]
	if nu == nil || !nu.seen.After(since) {
		return usageRate{}, false
	}
	return nu.node.rate()
}

// containerRates is a pod's containers' usage, if its node was scraped
// after since and every one of them has a rate, as metrics-server
// reports only whole pods.
func (m *metricsStore) containerRates(pod podKey, since time.Time) (map[string]usageRate, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, nu := range m.nodes {
		ctrs, ok := nu.pods[pod]
		if !ok || len(ctrs) == 0 || !nu.seen.After(since) {
			continue
		}
		out := map[string]usageRate{}
		for name, pair := range ctrs {
			r, ok := pair.rate()
			if !ok {
				return nil, false
			}
			out[name] = r
		}
		return out, true
	}
	return nil, false
}

// markAsked notes a request to the metrics API, at now.
func (m *metricsStore) markAsked(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = now
}

// askedSince is whether the metrics API was asked after t.
func (m *metricsStore) askedSince(t time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.asked.After(t)
}

// toScrape is an agent's samples as a scrape.
func toScrape(samples []promSample) scrape {
	var node usagePoint
	points := map[podKey]map[string]*usagePoint{}
	point := func(s promSample) *usagePoint {
		pod, ctr := podKey{s.labels["namespace"], s.labels["pod"]}, s.labels["container"]
		if pod.name == "" || ctr == "" {
			return &usagePoint{} // not a pod's: dropped
		}
		if points[pod] == nil {
			points[pod] = map[string]*usagePoint{}
		}
		if points[pod][ctr] == nil {
			points[pod][ctr] = &usagePoint{}
		}
		return points[pod][ctr]
	}
	for _, s := range samples {
		switch s.name {
		case "node_cpu_usage_seconds_total":
			node.cpu, node.at = s.value, s.time
		case "node_memory_working_set_bytes":
			node.mem = uint64(s.value)
		case "container_cpu_usage_seconds_total":
			p := point(s)
			p.cpu, p.at = s.value, s.time
		case "container_memory_working_set_bytes":
			point(s).mem = uint64(s.value)
		}
	}
	sc := scrape{containers: map[podKey]map[string]usagePoint{}}
	if !node.at.IsZero() {
		sc.node = &node
	}
	// a container without its CPU time has no usage
	for pod, ctrs := range points {
		for name, p := range ctrs {
			if p.at.IsZero() {
				continue
			}
			if sc.containers[pod] == nil {
				sc.containers[pod] = map[string]usagePoint{}
			}
			sc.containers[pod][name] = *p
		}
	}
	return sc
}
