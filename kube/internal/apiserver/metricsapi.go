package apiserver

import (
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
)

// The metrics API (metrics.k8s.io/v1beta1), as metrics-server serves it:
// nodes' and pods' usage from the agents' scrapes, read-only and kept in
// memory, never stored. kubectl top and the autoscaler read it.
func init() {
	register(nodeMetricsKind)
	register(podMetricsKind)
}

var metricsVerbs = metav1.Verbs{"get", "list"}

func nodeMetricsKind() *resource {
	return &resource{
		gvk:    metricsv1beta1.SchemeGroupVersion.WithKind("NodeMetrics"),
		plural: "nodes", singular: "",
		newObj: func() runtime.Object { return &metricsv1beta1.NodeMetrics{} },
		verbs:  metricsVerbs, serve: (*Server).serveNodeMetrics,
	}
}

func podMetricsKind() *resource {
	return &resource{
		gvk:    metricsv1beta1.SchemeGroupVersion.WithKind("PodMetrics"),
		plural: "pods", singular: "", namespaced: true,
		newObj: func() runtime.Object { return &metricsv1beta1.PodMetrics{} },
		verbs:  metricsVerbs, serve: (*Server).servePodMetrics,
	}
}

// metricsRequest checks that r is a get or a list, answering it if not.
func metricsRequest(w http.ResponseWriter, r *http.Request, t target) bool {
	if r.Method != http.MethodGet || isTrue(r.URL.Query().Get("watch")) {
		verb := strings.ToLower(r.Method)
		if r.Method == http.MethodGet {
			verb = "watch"
		}
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), verb))
		return false
	}
	return true
}

func (s *Server) serveNodeMetrics(w http.ResponseWriter, r *http.Request, t target) {
	if !metricsRequest(w, r, t) {
		return
	}
	s.metrics.markAsked(s.now())
	nodes := s.byGV[corev1.SchemeGroupVersion]["nodes"]
	sel, err := parseSelector(r.URL.Query(), nodes)
	if err != nil {
		writeStatus(w, err)
		return
	}
	objs, err := s.storedList(nodes, "")
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	since := s.now().Add(-metricsStale)
	items := []metricsv1beta1.NodeMetrics{}
	for _, obj := range objs {
		n := obj.(*corev1.Node)
		if t.name != "" && n.Name != t.name || !sel.matches(n) {
			continue
		}
		if u, ok := s.metrics.nodeRate(n.Name, since); ok {
			items = append(items, metricsv1beta1.NodeMetrics{
				ObjectMeta: metricsMeta(n.ObjectMeta, s.now()),
				Timestamp:  metav1.NewTime(u.at), Window: metav1.Duration{Duration: u.window}, Usage: usageList(u),
			})
		}
	}
	tm := metav1.TypeMeta{Kind: "NodeMetrics", APIVersion: metricsv1beta1.SchemeGroupVersion.String()}
	if t.name != "" {
		if len(items) == 0 {
			writeStatus(w, apierrors.NewNotFound(t.res.groupResource(), t.name))
			return
		}
		items[0].TypeMeta = tm
		writeJSON(w, http.StatusOK, &items[0])
		return
	}
	tm.Kind += "List"
	writeJSON(w, http.StatusOK, &metricsv1beta1.NodeMetricsList{TypeMeta: tm, Items: items})
}

func (s *Server) servePodMetrics(w http.ResponseWriter, r *http.Request, t target) {
	if !metricsRequest(w, r, t) {
		return
	}
	s.metrics.markAsked(s.now())
	pods := s.byGV[corev1.SchemeGroupVersion]["pods"]
	sel, err := parseSelector(r.URL.Query(), pods)
	if err != nil {
		writeStatus(w, err)
		return
	}
	objs, err := s.storedList(pods, t.ns)
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	since := s.now().Add(-metricsStale)
	items := []metricsv1beta1.PodMetrics{}
	for _, obj := range objs {
		p := obj.(*corev1.Pod)
		if t.name != "" && p.Name != t.name || !sel.matches(p) {
			continue
		}
		if rates, ok := s.metrics.containerRates(podKey{p.Namespace, p.Name}, since); ok {
			items = append(items, podMetrics(p, rates, s.now()))
		}
	}
	tm := metav1.TypeMeta{Kind: "PodMetrics", APIVersion: metricsv1beta1.SchemeGroupVersion.String()}
	if t.name != "" {
		if len(items) == 0 {
			writeStatus(w, apierrors.NewNotFound(t.res.groupResource(), t.name))
			return
		}
		items[0].TypeMeta = tm
		writeJSON(w, http.StatusOK, &items[0])
		return
	}
	tm.Kind += "List"
	writeJSON(w, http.StatusOK, &metricsv1beta1.PodMetricsList{TypeMeta: tm, Items: items})
}

// podMetrics is pod p's metrics from its containers' rates, in the
// order of its spec; the newest sample's time, the longest window.
func podMetrics(p *corev1.Pod, rates map[string]usageRate, now time.Time) metricsv1beta1.PodMetrics {
	pm := metricsv1beta1.PodMetrics{ObjectMeta: metricsMeta(p.ObjectMeta, now), Containers: []metricsv1beta1.ContainerMetrics{}}
	var names []string
	for _, cs := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for _, c := range cs {
			names = append(names, c.Name)
		}
	}
	for name := range rates { // a container the spec doesn't have last
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		u, ok := rates[name]
		if !ok {
			continue
		}
		pm.Containers = append(pm.Containers, metricsv1beta1.ContainerMetrics{Name: name, Usage: usageList(u)})
		if u.at.After(pm.Timestamp.Time) {
			pm.Timestamp = metav1.NewTime(u.at)
		}
		pm.Window.Duration = max(pm.Window.Duration, u.window)
	}
	return pm
}

// metricsMeta is a metrics object's metadata, from its node's or pod's.
func metricsMeta(m metav1.ObjectMeta, now time.Time) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: m.Name, Namespace: m.Namespace, Labels: m.Labels, CreationTimestamp: metav1.NewTime(now.Truncate(time.Second))}
}

// usageList is u as cpu (in nanocores, as metrics-server gives it) and
// memory.
func usageList(u usageRate) corev1.ResourceList {
	nano := int64(math.Round(max(u.cores, 0) * 1e9))
	return corev1.ResourceList{
		corev1.ResourceCPU:    *apiresource.NewScaledQuantity(nano, apiresource.Nano),
		corev1.ResourceMemory: *apiresource.NewQuantity(int64(u.mem), apiresource.BinarySI),
	}
}
