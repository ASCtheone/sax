package dashboard

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// maxEvents bounds the events page: the newest first.
const maxEvents = 300

type podRow struct {
	Ref        Ref       `json:"ref"`
	Status     string    `json:"status"`
	Ready      string    `json:"ready"`
	Restarts   int32     `json:"restarts"`
	Node       string    `json:"node"`
	IP         string    `json:"ip"`
	Containers []string  `json:"containers"`
	Created    time.Time `json:"created"`
}

func (s *Server) pods(w http.ResponseWriter, r *http.Request) {
	list, err := s.c.Kube.CoreV1().Pods(r.URL.Query().Get("ns")).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]podRow, 0, len(list.Items))
	for i := range list.Items {
		p := &list.Items[i]
		ready, restarts := 0, int32(0)
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Ready {
				ready++
			}
			restarts += cs.RestartCount
		}
		names := make([]string, 0, len(p.Spec.Containers))
		for _, c := range p.Spec.Containers {
			names = append(names, c.Name)
		}
		out = append(out, podRow{Ref: refOf(gvrPods, p.ObjectMeta), Status: podStatus(p),
			Ready: fmt.Sprintf("%d/%d", ready, len(p.Spec.Containers)), Restarts: restarts,
			Node: p.Spec.NodeName, IP: p.Status.PodIP, Containers: names, Created: p.CreationTimestamp.Time})
	}
	sortRefs(out, func(p podRow) Ref { return p.Ref })
	writeJSON(w, http.StatusOK, out)
}

// podStatus is what kubectl get pods shows, roughly: a container's
// waiting or terminated reason over the pod's phase.
func podStatus(p *corev1.Pod) string {
	if p.DeletionTimestamp != nil {
		return "Terminating"
	}
	for _, cs := range p.Status.InitContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" {
			return "Init:" + w.Reason
		}
	}
	st := string(p.Status.Phase)
	if p.Status.Reason != "" {
		st = p.Status.Reason
	}
	for _, cs := range p.Status.ContainerStatuses {
		switch {
		case cs.State.Waiting != nil && cs.State.Waiting.Reason != "":
			return cs.State.Waiting.Reason
		case cs.State.Terminated != nil && cs.State.Terminated.Reason != "" && p.Status.Phase != corev1.PodSucceeded:
			st = cs.State.Terminated.Reason
		}
	}
	return st
}

func sortRefs[T any](rows []T, ref func(T) Ref) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := ref(rows[i]), ref(rows[j])
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
}

type serviceRow struct {
	Ref       Ref       `json:"ref"`
	Type      string    `json:"type"`
	ClusterIP string    `json:"clusterIP"`
	External  []string  `json:"external"`
	Ports     []string  `json:"ports"`
	Created   time.Time `json:"created"`
}

func (s *Server) services(w http.ResponseWriter, r *http.Request) {
	list, err := s.c.Kube.CoreV1().Services(r.URL.Query().Get("ns")).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]serviceRow, 0, len(list.Items))
	for _, svc := range list.Items {
		row := serviceRow{Ref: refOf(gvrServices, svc.ObjectMeta), Type: string(svc.Spec.Type),
			ClusterIP: svc.Spec.ClusterIP, External: append([]string{}, svc.Spec.ExternalIPs...), Ports: []string{},
			Created: svc.CreationTimestamp.Time}
		for _, in := range svc.Status.LoadBalancer.Ingress {
			row.External = append(row.External, in.IP+in.Hostname)
		}
		for _, p := range svc.Spec.Ports {
			port := fmt.Sprintf("%d/%s", p.Port, p.Protocol)
			if p.NodePort != 0 {
				port = fmt.Sprintf("%d:%d/%s", p.Port, p.NodePort, p.Protocol)
			}
			row.Ports = append(row.Ports, port)
		}
		out = append(out, row)
	}
	sortRefs(out, func(v serviceRow) Ref { return v.Ref })
	writeJSON(w, http.StatusOK, out)
}

type ingressRow struct {
	Ref     Ref       `json:"ref"`
	Class   string    `json:"class"`
	Rules   []string  `json:"rules"`
	Address []string  `json:"address"`
	TLS     bool      `json:"tls"`
	Created time.Time `json:"created"`
}

func (s *Server) ingresses(w http.ResponseWriter, r *http.Request) {
	list, err := s.c.Kube.NetworkingV1().Ingresses(r.URL.Query().Get("ns")).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]ingressRow, 0, len(list.Items))
	for _, in := range list.Items {
		row := ingressRow{Ref: refOf(gvrIngresses, in.ObjectMeta), Rules: []string{}, Address: []string{},
			TLS: len(in.Spec.TLS) > 0, Created: in.CreationTimestamp.Time}
		if in.Spec.IngressClassName != nil {
			row.Class = *in.Spec.IngressClassName
		}
		for _, rule := range in.Spec.Rules {
			if rule.HTTP == nil {
				continue
			}
			for _, p := range rule.HTTP.Paths {
				to := ""
				if b := p.Backend.Service; b != nil {
					to = b.Name + ":" + b.Port.Name
					if b.Port.Number != 0 {
						to = fmt.Sprintf("%s:%d", b.Name, b.Port.Number)
					}
				}
				row.Rules = append(row.Rules, strings.TrimSpace(rule.Host+p.Path+" → "+to))
			}
		}
		for _, lb := range in.Status.LoadBalancer.Ingress {
			row.Address = append(row.Address, lb.IP+lb.Hostname)
		}
		out = append(out, row)
	}
	sortRefs(out, func(v ingressRow) Ref { return v.Ref })
	writeJSON(w, http.StatusOK, out)
}

type claimRow struct {
	Ref          Ref       `json:"ref"`
	Status       string    `json:"status"`
	Volume       string    `json:"volume"`
	Capacity     string    `json:"capacity"`
	AccessModes  []string  `json:"accessModes"`
	StorageClass string    `json:"storageClass"`
	Created      time.Time `json:"created"`
}

func (s *Server) claims(w http.ResponseWriter, r *http.Request) {
	list, err := s.c.Kube.CoreV1().PersistentVolumeClaims(r.URL.Query().Get("ns")).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]claimRow, 0, len(list.Items))
	for _, c := range list.Items {
		row := claimRow{Ref: refOf(gvrClaims, c.ObjectMeta), Status: string(c.Status.Phase), Volume: c.Spec.VolumeName,
			AccessModes: []string{}, Created: c.CreationTimestamp.Time}
		if q, ok := c.Status.Capacity[corev1.ResourceStorage]; ok {
			row.Capacity = q.String()
		}
		for _, m := range c.Spec.AccessModes {
			row.AccessModes = append(row.AccessModes, string(m))
		}
		if c.Spec.StorageClassName != nil {
			row.StorageClass = *c.Spec.StorageClassName
		}
		out = append(out, row)
	}
	sortRefs(out, func(v claimRow) Ref { return v.Ref })
	writeJSON(w, http.StatusOK, out)
}

type eventRow struct {
	Ref     Ref       `json:"ref"`
	Type    string    `json:"type"`
	Reason  string    `json:"reason"`
	Object  string    `json:"object"`
	Message string    `json:"message"`
	Count   int32     `json:"count"`
	Last    time.Time `json:"last"`
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	list, err := s.c.Kube.CoreV1().Events(r.URL.Query().Get("ns")).List(r.Context(), metav1.ListOptions{})
	if apierrors.IsNotFound(err) { // a server that keeps no events (sax k's before k8.1)
		writeJSON(w, http.StatusOK, []eventRow{})
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]eventRow, 0, len(list.Items))
	for _, e := range list.Items {
		count := e.Count
		if e.Series != nil { // events.k8s.io/v1's repeats
			count = e.Series.Count
		}
		if count == 0 {
			count = 1
		}
		out = append(out, eventRow{Ref: refOf(gvrEvents, e.ObjectMeta), Type: e.Type, Reason: e.Reason,
			Object:  strings.ToLower(e.InvolvedObject.Kind) + "/" + e.InvolvedObject.Name,
			Message: e.Message, Count: count, Last: eventTime(&e)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Last.After(out[j].Last) })
	if len(out) > maxEvents {
		out = out[:maxEvents]
	}
	writeJSON(w, http.StatusOK, out)
}

func eventTime(e *corev1.Event) time.Time {
	if e.Series != nil && !e.Series.LastObservedTime.IsZero() {
		return e.Series.LastObservedTime.Time
	}
	for _, t := range []time.Time{e.LastTimestamp.Time, e.EventTime.Time, e.FirstTimestamp.Time} {
		if !t.IsZero() {
			return t
		}
	}
	return e.CreationTimestamp.Time
}
