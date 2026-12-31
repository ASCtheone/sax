package apiserver

import (
	"slices"
	"sort"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
)

// customKinds are the kinds CRDs define, served next to the built-in ones
// (whose maps, byGV and order, never change after New). CRDs come and go
// while the server serves, so these are behind a lock.
type customKinds struct {
	mu sync.RWMutex
	// byCRD is each CRD's served versions, the stored version first
	byCRD map[string][]*resource
	// revs is the store revision each CRD was last seen at (deletions
	// too), so an older sighting never undoes a newer one
	revs map[string]int64
	byGV map[schema.GroupVersion]map[string]*resource
	// all is every CRD's resources, by CRD name
	all []*resource
	// synced is the revision SyncCRDs has applied, while it runs
	synced  int64
	syncing bool
	changed chan struct{} // closed when synced moves
}

func newCustomKinds() *customKinds {
	return &customKinds{byCRD: map[string][]*resource{}, revs: map[string]int64{},
		byGV: map[schema.GroupVersion]map[string]*resource{}, changed: make(chan struct{})}
}

// set makes CRD name's resources rs (none: it is gone), as of revision
// rev; an older revision than the last seen changes nothing.
func (c *customKinds) set(name string, rs []*resource, rev int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setLocked(name, rs, rev)
	c.rebuild()
}

func (c *customKinds) setLocked(name string, rs []*resource, rev int64) {
	if rev < c.revs[name] {
		return
	}
	c.revs[name] = rev
	if len(rs) == 0 {
		delete(c.byCRD, name)
	} else {
		c.byCRD[name] = rs
	}
}

// replace makes the CRDs exactly byName, as of rev: a fresh list.
func (c *customKinds) replace(byName map[string][]*resource, rev int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name := range c.byCRD {
		if _, ok := byName[name]; !ok {
			c.setLocked(name, nil, rev)
		}
	}
	for name, rs := range byName {
		c.setLocked(name, rs, rev)
	}
	c.rebuild()
	c.advance(rev)
}

// rebuild remakes the lookups from byCRD; with mu held.
func (c *customKinds) rebuild() {
	names := make([]string, 0, len(c.byCRD))
	for n := range c.byCRD {
		names = append(names, n)
	}
	sort.Strings(names)
	c.byGV = map[schema.GroupVersion]map[string]*resource{}
	c.all = nil
	for _, n := range names {
		for _, r := range c.byCRD[n] {
			gv := r.gvk.GroupVersion()
			if c.byGV[gv] == nil {
				c.byGV[gv] = map[string]*resource{}
			}
			c.byGV[gv][r.plural] = r
			c.all = append(c.all, r)
		}
	}
}

func (c *customKinds) lookup(gv schema.GroupVersion, plural string) *resource {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.byGV[gv][plural]
}

func (c *customKinds) servesGV(gv schema.GroupVersion) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.byGV[gv] != nil
}

// resources is every served version of every CRD.
func (c *customKinds) resources() []*resource {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return slices.Clone(c.all)
}

// stored is one resource per CRD (its stored version), for what goes
// through every object once (namespace deletion, orphaning).
func (c *customKinds) stored() []*resource {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []*resource
	for _, rs := range c.byCRD {
		out = append(out, rs[0])
	}
	return out
}

// groupVersions is the CRDs' group versions, each group's by Kubernetes'
// version priority (v1 before v1beta1 before v1alpha1).
func (c *customKinds) groupVersions() []schema.GroupVersion {
	c.mu.RLock()
	defer c.mu.RUnlock()
	gvs := make([]schema.GroupVersion, 0, len(c.byGV))
	for gv := range c.byGV {
		gvs = append(gvs, gv)
	}
	sort.Slice(gvs, func(i, j int) bool {
		if gvs[i].Group != gvs[j].Group {
			return gvs[i].Group < gvs[j].Group
		}
		return version.CompareKubeAwareVersionStrings(gvs[i].Version, gvs[j].Version) > 0
	})
	return gvs
}

// advance records that the sync applied revision rev; with mu held.
func (c *customKinds) advance(rev int64) {
	if rev > c.synced {
		c.synced = rev
		close(c.changed)
		c.changed = make(chan struct{})
	}
}

func (c *customKinds) applied(rev int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.advance(rev)
}

func (c *customKinds) setSyncing(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncing = on
}

// waitFor waits, up to d, until the sync has applied revision rev: so a
// CRD this server wrote is served when the write returns. Without a sync
// running, it returns at once.
func (c *customKinds) waitFor(rev int64, d time.Duration) {
	deadline := time.After(d)
	for {
		c.mu.RLock()
		done, ch := !c.syncing || c.synced >= rev, c.changed
		c.mu.RUnlock()
		if done {
			return
		}
		select {
		case <-ch:
		case <-deadline:
			return
		}
	}
}

// lookup is the resource gv's plural names: a built-in one, else a CRD's.
func (s *Server) lookup(gv schema.GroupVersion, plural string) *resource {
	if r := s.byGV[gv][plural]; r != nil {
		return r
	}
	if r := s.custom.lookup(gv, plural); r != nil {
		return r
	}
	return s.customFromStore(gv, plural)
}

// servesGV is whether gv has any resources.
func (s *Server) servesGV(gv schema.GroupVersion) bool {
	return s.byGV[gv] != nil || s.custom.servesGV(gv)
}

// allResources is every resource served, built-in then custom, in
// discovery's order.
func (s *Server) allResources() []*resource {
	return append(slices.Clone(s.order), s.custom.resources()...)
}

// stored is every kind stored, once each (a CRD's at one version).
func (s *Server) stored() []*resource {
	return append(slices.Clone(s.order), s.custom.stored()...)
}

// allGroupVersions is the API groups' versions after core/v1: the
// built-in ones, then the CRDs'.
func (s *Server) allGroupVersions() []schema.GroupVersion {
	gvs := slices.Clone(s.groupVersions)
	for _, gv := range s.custom.groupVersions() {
		if !slices.Contains(gvs, gv) {
			gvs = append(gvs, gv)
		}
	}
	return gvs
}
