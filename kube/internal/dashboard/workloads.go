package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Ref names an object for the YAML view and the changes.
type Ref struct {
	Group     string `json:"group"`
	Version   string `json:"version"`
	Resource  string `json:"resource"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (r Ref) gvr() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: r.Group, Version: r.Version, Resource: r.Resource}
}

var (
	gvrNodes        = schema.GroupVersionResource{Version: "v1", Resource: "nodes"}
	gvrPods         = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	gvrServices     = schema.GroupVersionResource{Version: "v1", Resource: "services"}
	gvrClaims       = schema.GroupVersionResource{Version: "v1", Resource: "persistentvolumeclaims"}
	gvrEvents       = schema.GroupVersionResource{Version: "v1", Resource: "events"}
	gvrDeployments  = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	gvrStatefulSets = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}
	gvrDaemonSets   = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}
	gvrJobs         = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
	gvrCronJobs     = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
	gvrIngresses    = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}
	gvrCRDs         = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
)

func refOf(g schema.GroupVersionResource, m metav1.ObjectMeta) Ref {
	return Ref{Group: g.Group, Version: g.Version, Resource: g.Resource, Namespace: m.Namespace, Name: m.Name}
}

// workloadRow is a Deployment, StatefulSet, DaemonSet, Job or CronJob.
type workloadRow struct {
	Ref         Ref       `json:"ref"`
	Kind        string    `json:"kind"`
	Ready       string    `json:"ready"`
	Replicas    *int32    `json:"replicas,omitempty"` // desired, for scaling
	Status      string    `json:"status"`
	Images      []string  `json:"images"`
	Created     time.Time `json:"created"`
	Scalable    bool      `json:"scalable"`
	Restartable bool      `json:"restartable"`
}

// lister lists one kind of workload in a namespace ("" for all).
type lister func(ctx context.Context, ns string) ([]workloadRow, error)

func (s *Server) workloads(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("ns")
	out := []workloadRow{}
	for _, l := range []lister{s.deployments, s.statefulSets, s.daemonSets, s.jobs, s.cronJobs} {
		rows, err := l(r.Context(), ns)
		if err != nil {
			writeErr(w, err)
			return
		}
		out = append(out, rows...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Ref.Namespace != b.Ref.Namespace {
			return a.Ref.Namespace < b.Ref.Namespace
		}
		return a.Ref.Name < b.Ref.Name
	})
	writeJSON(w, http.StatusOK, out)
}

func images(spec corev1.PodSpec) []string {
	out := make([]string, 0, len(spec.Containers))
	for _, c := range spec.Containers {
		out = append(out, c.Image)
	}
	return out
}

func (s *Server) deployments(ctx context.Context, ns string) ([]workloadRow, error) {
	list, err := s.c.Kube.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]workloadRow, 0, len(list.Items))
	for _, d := range list.Items {
		want := replicas(d.Spec.Replicas)
		out = append(out, workloadRow{Ref: refOf(gvrDeployments, d.ObjectMeta), Kind: "Deployment",
			Ready: fmt.Sprintf("%d/%d", d.Status.ReadyReplicas, want), Replicas: &want,
			Status: deploymentStatus(&d), Images: images(d.Spec.Template.Spec), Created: d.CreationTimestamp.Time,
			Scalable: true, Restartable: true})
	}
	return out, nil
}

func replicas(p *int32) int32 {
	if p == nil {
		return 1
	}
	return *p
}

func deploymentStatus(d *appsv1.Deployment) string {
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse {
			return "Stalled: " + c.Reason
		}
	}
	want := replicas(d.Spec.Replicas)
	switch {
	case d.Status.UpdatedReplicas < want || d.Status.Replicas > want:
		return "Rolling out"
	case d.Status.AvailableReplicas < want:
		return "Unavailable"
	}
	return "Available"
}

func (s *Server) statefulSets(ctx context.Context, ns string) ([]workloadRow, error) {
	list, err := s.c.Kube.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]workloadRow, 0, len(list.Items))
	for _, ss := range list.Items {
		want := replicas(ss.Spec.Replicas)
		st := "Available"
		if ss.Status.ReadyReplicas < want {
			st = "Unavailable"
		}
		out = append(out, workloadRow{Ref: refOf(gvrStatefulSets, ss.ObjectMeta), Kind: "StatefulSet",
			Ready: fmt.Sprintf("%d/%d", ss.Status.ReadyReplicas, want), Replicas: &want, Status: st,
			Images: images(ss.Spec.Template.Spec), Created: ss.CreationTimestamp.Time, Scalable: true, Restartable: true})
	}
	return out, nil
}

func (s *Server) daemonSets(ctx context.Context, ns string) ([]workloadRow, error) {
	list, err := s.c.Kube.AppsV1().DaemonSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]workloadRow, 0, len(list.Items))
	for _, d := range list.Items {
		st := "Available"
		if d.Status.NumberReady < d.Status.DesiredNumberScheduled {
			st = "Unavailable"
		}
		out = append(out, workloadRow{Ref: refOf(gvrDaemonSets, d.ObjectMeta), Kind: "DaemonSet",
			Ready:  fmt.Sprintf("%d/%d", d.Status.NumberReady, d.Status.DesiredNumberScheduled),
			Status: st, Images: images(d.Spec.Template.Spec), Created: d.CreationTimestamp.Time, Restartable: true})
	}
	return out, nil
}

func (s *Server) jobs(ctx context.Context, ns string) ([]workloadRow, error) {
	list, err := s.c.Kube.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]workloadRow, 0, len(list.Items))
	for _, j := range list.Items {
		out = append(out, workloadRow{Ref: refOf(gvrJobs, j.ObjectMeta), Kind: "Job",
			Ready:  fmt.Sprintf("%d/%d", j.Status.Succeeded, replicas(j.Spec.Completions)),
			Status: jobStatus(&j), Images: images(j.Spec.Template.Spec), Created: j.CreationTimestamp.Time})
	}
	return out, nil
}

func jobStatus(j *batchv1.Job) string {
	for _, c := range j.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return "Complete"
		case batchv1.JobFailed:
			return "Failed: " + c.Reason
		case batchv1.JobSuspended:
			return "Suspended"
		}
	}
	return fmt.Sprintf("Running (%d active, %d failed)", j.Status.Active, j.Status.Failed)
}

func (s *Server) cronJobs(ctx context.Context, ns string) ([]workloadRow, error) {
	list, err := s.c.Kube.BatchV1().CronJobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]workloadRow, 0, len(list.Items))
	for _, c := range list.Items {
		st := "Scheduled " + c.Spec.Schedule
		if c.Spec.Suspend != nil && *c.Spec.Suspend {
			st = "Suspended"
		}
		if c.Status.LastScheduleTime != nil {
			st += ", last " + c.Status.LastScheduleTime.UTC().Format(time.RFC3339)
		}
		out = append(out, workloadRow{Ref: refOf(gvrCronJobs, c.ObjectMeta), Kind: "CronJob",
			Ready:  fmt.Sprintf("%d active", len(c.Status.Active)),
			Status: st, Images: images(c.Spec.JobTemplate.Spec.Template.Spec), Created: c.CreationTimestamp.Time})
	}
	return out, nil
}
