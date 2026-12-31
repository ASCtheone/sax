package cmmonitor

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/asc/sax/internal/kctl"
)

// Cluster watches a sax k cluster's objects; kctl.Client is one.
type Cluster interface {
	Watch(ctx context.Context, resource string, s kctl.Selector, fn func(kctl.Event)) error
}

// pendingCheckEvery is how often Pending pods are checked against
// --k-pending-after between their events.
const pendingCheckEvery = 30 * time.Second

// adminKubeconfigs are sax k's admin kubeconfigs: the server's as root,
// else the user's (kube's DefaultDataDir).
func adminKubeconfigs(home string) []string {
	out := []string{"/var/lib/sax/k/admin.kubeconfig"}
	if home != "" {
		out = append(out, filepath.Join(home, ".sax", "k", "admin.kubeconfig"))
	}
	return out
}

// ResolveKubeconfig reads --kubeconfig: "" or "off" is no cluster, "auto"
// sax k's admin kubeconfig when one exists, anything else a file.
func ResolveKubeconfig(spec, home string, exists func(string) bool) string {
	switch spec {
	case "", "off", "none":
		return ""
	case "auto":
		for _, p := range adminKubeconfigs(home) {
			if exists(p) {
				return p
			}
		}
		return ""
	}
	return spec
}

// clusterWatch is one resource the monitor follows.
type clusterWatch struct {
	resource string
	scope    kctl.Selector
	handle   func(kctl.Event, time.Time) []Alert
}

// watchCluster follows the cluster's nodes, pods and jobs, and checks
// Pending pods on a timer, until ctx ends.
func (m *Monitor) watchCluster(ctx context.Context) {
	if m.deps.Cluster == nil {
		return
	}
	tr := newKubeTracker(m.cfg.PendingAfter)
	all := kctl.Selector{AllNamespaces: true}
	watches := []clusterWatch{{"nodes", kctl.Selector{}, tr.node}, {"pods", all, tr.pod}, {"jobs", all, tr.job}}
	var wg sync.WaitGroup
	for _, w := range watches {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.followCluster(ctx, w)
		}()
	}
	every(ctx, m.PendingCheckEvery, nil, func() {
		for _, a := range tr.tick(m.deps.Now()) {
			m.raise(ctx, a)
		}
	})
	wg.Wait()
}

// followCluster watches one resource, reconnecting with backoff.
func (m *Monitor) followCluster(ctx context.Context, w clusterWatch) {
	wait := 500 * time.Millisecond
	for ctx.Err() == nil {
		started := time.Now()
		err := m.deps.Cluster.Watch(ctx, w.resource, w.scope, func(e kctl.Event) {
			for _, a := range w.handle(e, m.deps.Now()) {
				m.raise(ctx, a)
			}
		})
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 10*time.Second {
			wait = 500 * time.Millisecond
		}
		m.deps.Logf("cluster %s watch: %v; reconnecting in %s", w.resource, errOrEnded(err), wait)
		if sleepCtx(ctx, wait) != nil {
			return
		}
		wait = min(wait*2, m.MaxBackoff)
	}
}

func errOrEnded(err error) string {
	if err == nil {
		return "ended"
	}
	return err.Error()
}
