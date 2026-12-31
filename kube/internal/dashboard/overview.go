package dashboard

import (
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// nodeRow is a node on the overview. CPU is in millicores, memory in bytes;
// the usage fields are absent without metrics.
type nodeRow struct {
	Ref       Ref       `json:"ref"`
	Status    string    `json:"status"`
	Ready     bool      `json:"ready"`
	Roles     []string  `json:"roles"`
	Address   string    `json:"address"`
	Version   string    `json:"version"`
	Pods      int       `json:"pods"`
	CPU       *int64    `json:"cpu,omitempty"`
	CPUCap    int64     `json:"cpuCapacity"`
	Memory    *int64    `json:"memory,omitempty"`
	MemoryCap int64     `json:"memoryCapacity"`
	Created   time.Time `json:"created"`
}

type nsRow struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type overviewResp struct {
	Nodes        []nodeRow      `json:"nodes"`
	Namespaces   []nsRow        `json:"namespaces"`
	Problems     []Problem      `json:"problems"`
	PodPhases    map[string]int `json:"podPhases"`
	MetricsError string         `json:"metricsError,omitempty"`
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	nodes, err := s.c.Kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	pods, err := s.c.Kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	nss, err := s.c.Kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	jobs, err := s.c.Kube.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	now := s.now()
	resp := overviewResp{Nodes: []nodeRow{}, Namespaces: []nsRow{}, Problems: []Problem{}, PodPhases: map[string]int{}}
	perNode := map[string]int{}
	for i := range pods.Items {
		p := &pods.Items[i]
		resp.PodPhases[string(p.Status.Phase)]++
		if p.Spec.NodeName != "" && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			perNode[p.Spec.NodeName]++
		}
		resp.Problems = append(resp.Problems, podProblems(p, now, s.pending)...)
	}
	usage, merr := s.nodeUsage(r)
	if merr != "" {
		resp.MetricsError = merr
	}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		row := makeNodeRow(n, perNode[n.Name])
		if u, ok := usage[n.Name]; ok {
			row.CPU, row.Memory = &u[0], &u[1]
		}
		resp.Nodes = append(resp.Nodes, row)
		if pr, ok := nodeProblem(n); ok {
			resp.Problems = append(resp.Problems, pr)
		}
	}
	for i := range jobs.Items {
		if pr, ok := jobProblem(&jobs.Items[i]); ok {
			resp.Problems = append(resp.Problems, pr)
		}
	}
	for _, n := range nss.Items {
		resp.Namespaces = append(resp.Namespaces, nsRow{Name: n.Name, Status: string(n.Status.Phase)})
	}
	sort.Slice(resp.Nodes, func(i, j int) bool { return resp.Nodes[i].Ref.Name < resp.Nodes[j].Ref.Name })
	sort.Slice(resp.Namespaces, func(i, j int) bool { return resp.Namespaces[i].Name < resp.Namespaces[j].Name })
	writeJSON(w, http.StatusOK, resp)
}

// nodeUsage is each node's CPU (millicores) and memory (bytes) from
// metrics.k8s.io, or why there is none: metrics are optional.
func (s *Server) nodeUsage(r *http.Request) (map[string][2]int64, string) {
	if s.c.Metrics == nil {
		return nil, "metrics.k8s.io is not available"
	}
	list, err := s.c.Metrics.MetricsV1beta1().NodeMetricses().List(r.Context(), metav1.ListOptions{})
	if err != nil {
		return nil, err.Error()
	}
	out := map[string][2]int64{}
	for _, m := range list.Items {
		out[m.Name] = [2]int64{m.Usage.Cpu().MilliValue(), m.Usage.Memory().Value()}
	}
	return out, ""
}

func makeNodeRow(n *corev1.Node, pods int) nodeRow {
	row := nodeRow{Ref: refOf(gvrNodes, n.ObjectMeta), Status: "NotReady", Roles: []string{}, Pods: pods,
		Version: n.Status.NodeInfo.KubeletVersion, Created: n.CreationTimestamp.Time,
		CPUCap: n.Status.Allocatable.Cpu().MilliValue(), MemoryCap: n.Status.Allocatable.Memory().Value()}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			row.Status, row.Ready = "Ready", true
		}
	}
	if n.Spec.Unschedulable {
		row.Status += ",SchedulingDisabled"
	}
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			row.Address = a.Address
		}
	}
	for l := range n.Labels {
		if role, ok := strings.CutPrefix(l, "node-role.kubernetes.io/"); ok && role != "" {
			row.Roles = append(row.Roles, role)
		}
	}
	sort.Strings(row.Roles)
	return row
}

func (s *Server) namespaces(w http.ResponseWriter, r *http.Request) {
	list, err := s.c.Kube.CoreV1().Namespaces().List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	names := make([]string, 0, len(list.Items))
	for _, n := range list.Items {
		names = append(names, n.Name)
	}
	sort.Strings(names)
	writeJSON(w, http.StatusOK, names)
}
