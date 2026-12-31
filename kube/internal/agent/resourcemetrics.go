package agent

import (
	"context"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ResourceMetricsPath is where the agent's server gives its node's and
// containers' usage, in Prometheus' text format, as kubelet does (the
// metrics API in the server scrapes it).
const ResourceMetricsPath = "/metrics/resource"

// usageTTL is how long a collection is reused: one scrape, or the
// servers' scrapes together, ask the engine once.
const usageTTL = 2 * time.Second

// usageTimeout bounds a collection.
const usageTimeout = 10 * time.Second

// podContainerUsage is a pod's container's usage.
type podContainerUsage struct {
	namespace, pod, container string
	ContainerUsage
}

// usageSnapshot is a collection: the node's usage (nil: unknown) and its
// running containers'; failed is whether some figure couldn't be read.
type usageSnapshot struct {
	node       *NodeUsage
	containers []podContainerUsage
	failed     bool
}

// usageCache keeps the last collection for usageTTL. Its lock is held
// while collecting, so that scrapes at once share one.
type usageCache struct {
	mu   sync.Mutex
	at   time.Time
	last usageSnapshot
}

// get is a collection no older than usageTTL.
func (c *usageCache) get(ctx context.Context, engine Engine, node func(time.Time) (NodeUsage, error), now time.Time, logf func(string, ...any)) usageSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && now.Sub(c.at) < usageTTL && now.Sub(c.at) >= 0 {
		return c.last
	}
	ctx, cancel := context.WithTimeout(ctx, usageTimeout)
	defer cancel()
	c.last, c.at = collectUsage(ctx, engine, node, now, logf), now
	return c.last
}

// collectUsage reads the node's usage and each running pod container's.
func collectUsage(ctx context.Context, engine Engine, node func(time.Time) (NodeUsage, error), now time.Time, logf func(string, ...any)) usageSnapshot {
	var snap usageSnapshot
	if n, err := node(now); err == nil {
		snap.node = &n
	} else if err != errNoNodeUsage {
		logf("node usage: %v", err)
		snap.failed = true
	}
	se, ok := engine.(statsEngine)
	if !ok {
		return snap
	}
	states, err := engine.List(ctx)
	if err != nil {
		logf("container usage: %v", err)
		snap.failed = true
		return snap
	}
	for _, st := range states {
		ns, pod, ctr := st.Labels[podNamespaceLabel], st.Labels[podNameLabel], st.Labels[containerLabel]
		if !st.Running || pod == "" || ctr == "" || ctr == sandboxName {
			continue
		}
		u, ok, err := se.Stats(ctx, st.ID)
		if err != nil {
			logf("container usage: %s/%s %s: %v", ns, pod, ctr, err)
			snap.failed = true
			continue
		}
		if ok {
			snap.containers = append(snap.containers, podContainerUsage{namespace: ns, pod: pod, container: ctr, ContainerUsage: u})
		}
	}
	sort.Slice(snap.containers, func(i, j int) bool {
		a, b := snap.containers[i], snap.containers[j]
		return a.namespace+"/"+a.pod+"/"+a.container < b.namespace+"/"+b.pod+"/"+b.container
	})
	return snap
}

// metricHelp is each metric's HELP and TYPE, as kubelet's.
var metricHelp = []struct{ name, help, typ string }{
	{"container_cpu_usage_seconds_total", "[STABLE] Cumulative cpu time consumed by the container in core-seconds", "counter"},
	{"container_memory_working_set_bytes", "[STABLE] Current working set of the container in bytes", "gauge"},
	{"node_cpu_usage_seconds_total", "[STABLE] Cumulative cpu time consumed by the node in core-seconds", "counter"},
	{"node_memory_working_set_bytes", "[STABLE] Current working set of the node in bytes", "gauge"},
	{"scrape_error", "[ALPHA] 1 if there was an error while getting container metrics, 0 otherwise", "gauge"},
}

// writeExposition writes snap in Prometheus' text format, each sample
// with its time in milliseconds.
func writeExposition(w io.Writer, snap usageSnapshot) error {
	var b strings.Builder
	header := func(i int) {
		m := metricHelp[i]
		b.WriteString("# HELP " + m.name + " " + m.help + "\n# TYPE " + m.name + " " + m.typ + "\n")
	}
	header(0)
	for _, c := range snap.containers {
		sample(&b, "container_cpu_usage_seconds_total", containerLabels(c), c.CPU.Seconds(), c.Time)
	}
	header(1)
	for _, c := range snap.containers {
		sample(&b, "container_memory_working_set_bytes", containerLabels(c), float64(c.WorkingSet), c.Time)
	}
	header(2)
	if n := snap.node; n != nil {
		sample(&b, "node_cpu_usage_seconds_total", "", n.CPU.Seconds(), n.Time)
	}
	header(3)
	if n := snap.node; n != nil {
		sample(&b, "node_memory_working_set_bytes", "", float64(n.WorkingSet), n.Time)
	}
	header(4)
	failed := 0.0
	if snap.failed {
		failed = 1
	}
	b.WriteString("scrape_error " + formatValue(failed) + "\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func containerLabels(c podContainerUsage) string {
	return `container="` + escapeLabel(c.container) + `",namespace="` + escapeLabel(c.namespace) + `",pod="` + escapeLabel(c.pod) + `"`
}

func sample(b *strings.Builder, name, labels string, v float64, t time.Time) {
	b.WriteString(name)
	if labels != "" {
		b.WriteString("{" + labels + "}")
	}
	b.WriteString(" " + formatValue(v) + " " + strconv.FormatInt(t.UnixMilli(), 10) + "\n")
}

func formatValue(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// escapeLabel escapes a label value as the text format wants.
func escapeLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

// serveResourceMetrics is ResourceMetricsPath.
func (a *Agent) serveResourceMetrics(w http.ResponseWriter, r *http.Request) {
	snap := a.usage.get(r.Context(), a.engine, readNodeUsage, a.now(), a.logf)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_ = writeExposition(w, snap)
}
