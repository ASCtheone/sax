package apiserver

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/asc/sax/kube/internal/store"
)

// MetricsResolution is how often the server scrapes the node agents'
// usage (metrics-server's default); a CPU rate is over two scrapes.
const MetricsResolution = 15 * time.Second

const (
	// agentMetricsPath is the agent's resource metrics (as kubelet's).
	agentMetricsPath = "/metrics/resource"
	scrapeTimeout    = 10 * time.Second
	// metricsStale is how long a node's figures are served after its last
	// scrape: a node that stops answering drops out.
	metricsStale = 3 * MetricsResolution
	// followerIdle: a follower scrapes only while its metrics API was
	// asked this recently (the leader always does: the autoscaler, which
	// runs with the leader, reads it).
	followerIdle = 5 * time.Minute
)

// ScrapeMetrics scrapes every Ready node's agent every interval, until
// ctx ends, for the metrics API.
func (s *Server) ScrapeMetrics(ctx context.Context, interval time.Duration, logf func(string, ...any)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.scrapeRound(ctx, logf)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// scrapeRound scrapes the nodes, on the leader, or on a follower that was
// asked lately.
func (s *Server) scrapeRound(ctx context.Context, logf func(string, ...any)) {
	if !s.follower() || s.metrics.askedSince(s.now().Add(-followerIdle)) {
		s.scrapeNodes(ctx, logf)
	}
}

// scrapeNodes scrapes the Ready nodes at once, and forgets nodes that are
// gone.
func (s *Server) scrapeNodes(ctx context.Context, logf func(string, ...any)) {
	objs, err := s.storedList(s.byGV[corev1.SchemeGroupVersion]["nodes"], "")
	if err != nil {
		logf("metrics: list nodes: %v", err)
		return
	}
	names := map[string]bool{}
	var wg sync.WaitGroup
	for _, obj := range objs {
		n := obj.(*corev1.Node)
		names[n.Name] = true
		if !nodeReady(n) {
			continue
		}
		wg.Go(func() {
			sc, err := s.scrapeNode(ctx, n)
			if s.metrics.newFailure(n.Name, err) {
				logf("metrics: scrape node %s: %v", n.Name, err)
			}
			if err != nil {
				return
			}
			s.metrics.record(n.Name, sc, s.now())
		})
	}
	wg.Wait()
	s.metrics.keepNodes(names)
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// scrapeNode reads node n's agent's usage.
func (s *Server) scrapeNode(ctx context.Context, n *corev1.Node) (scrape, error) {
	u, err := agentURL(n, agentMetricsPath)
	if err != nil {
		return scrape{}, err
	}
	tr := s.nodeTransportFor(n)
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, scrapeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return scrape{}, err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return scrape{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return scrape{}, fmt.Errorf("%s: %s", u, resp.Status)
	}
	samples, err := parsePromText(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return scrape{}, fmt.Errorf("%s: %w", u, err)
	}
	return toScrape(samples), nil
}

// agentURL is path on node n's agent.
func agentURL(n *corev1.Node, path string) (*url.URL, error) {
	addr := nodeAddress(n)
	if addr == "" {
		return nil, fmt.Errorf("node %s has no address", n.Name)
	}
	port := int(n.Status.DaemonEndpoints.KubeletEndpoint.Port)
	if port == 0 {
		port = defaultAgentPort
	}
	return &url.URL{Scheme: "https", Host: net.JoinHostPort(addr, strconv.Itoa(port)), Path: path}, nil
}

// storedList is res's stored objects in namespace ns ("": all).
func (s *Server) storedList(res *resource, ns string) ([]runtime.Object, error) {
	var out []runtime.Object
	after := ""
	for {
		page, err := s.st.List(res.prefix(ns), store.ListOptions{Limit: 500, After: after})
		if err != nil {
			return nil, err
		}
		for _, kv := range page.Items {
			obj, err := res.decodeStored(kv)
			if err != nil {
				return nil, err
			}
			out = append(out, obj)
			after = kv.Key
		}
		if !page.More {
			return out, nil
		}
	}
}
