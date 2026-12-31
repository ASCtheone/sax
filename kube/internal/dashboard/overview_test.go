package dashboard

import (
	"errors"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
)

func node(name string, ready corev1.ConditionStatus) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
		Status: corev1.NodeStatus{
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready, Reason: "KubeletDown", Message: "gone"}},
			Addresses:   []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.1"}},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("4Gi")},
			NodeInfo:    corev1.NodeSystemInfo{KubeletVersion: "v1.37.0"},
		},
	}
}

func pod(ns, name, nodeName string, phase corev1.PodPhase, statuses ...corev1.ContainerStatus) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(testNow.Add(-time.Hour))},
		Spec:       corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{Name: "app", Image: "busybox"}}},
		Status:     corev1.PodStatus{Phase: phase, ContainerStatuses: statuses},
	}
}

func waiting(reason string) corev1.ContainerStatus {
	return corev1.ContainerStatus{Name: "app", RestartCount: 4, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}
}

func failedJob() *batchv1.Job {
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "once"},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}}}}
}

func TestOverviewListsNodesWithUsageAndProblems(t *testing.T) {
	r := newRig(t, []runtime.Object{
		node("node-1", corev1.ConditionTrue), node("node-2", corev1.ConditionFalse),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
		pod("default", "ok", "node-1", corev1.PodRunning),
		pod("default", "done", "node-1", corev1.PodSucceeded),
		pod("default", "crash", "node-2", corev1.PodRunning, waiting("CrashLoopBackOff")),
		pod("default", "stuck", "", corev1.PodPending),
		failedJob(),
	})
	nodesGVR := metricsv1beta1.SchemeGroupVersion.WithResource("nodes") // the fake would guess nodemetricses
	if err := r.metrics.Tracker().Create(nodesGVR, &metricsv1beta1.NodeMetrics{ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Usage: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("1Gi")}}, ""); err != nil {
		t.Fatal(err)
	}
	var o overviewResp
	r.get(t, "/api/overview", &o)
	if len(o.Nodes) != 2 || o.Nodes[0].Ref.Name != "node-1" || !o.Nodes[0].Ready || o.Nodes[1].Status != "NotReady" {
		t.Fatalf("nodes %+v", o.Nodes)
	}
	n1 := o.Nodes[0]
	if n1.Pods != 1 || n1.CPU == nil || *n1.CPU != 250 || *n1.Memory != 1<<30 || n1.CPUCap != 2000 ||
		n1.Address != "10.0.0.1" || len(n1.Roles) != 1 || n1.Roles[0] != "control-plane" {
		t.Errorf("node-1 %+v", n1)
	}
	if o.Nodes[1].CPU != nil {
		t.Error("node-2 has no metrics")
	}
	kinds := map[string]bool{}
	for _, p := range o.Problems {
		kinds[p.Kind+" "+p.Object] = true
	}
	for _, want := range []string{"CrashLoopBackOff pod/default/crash", "Pending pod/default/stuck", "NodeNotReady node/node-2", "JobFailed job/default/once"} {
		if !kinds[want] {
			t.Errorf("no problem %q in %v", want, kinds)
		}
	}
	if len(o.Namespaces) != 1 || o.PodPhases["Running"] != 2 || o.MetricsError != "" {
		t.Errorf("namespaces %v phases %v metrics %q", o.Namespaces, o.PodPhases, o.MetricsError)
	}
}

func TestOverviewWithoutMetrics(t *testing.T) {
	r := newRig(t, []runtime.Object{node("node-1", corev1.ConditionTrue)})
	r.metrics.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the server could not find the requested resource")
	})
	var o overviewResp
	r.get(t, "/api/overview", &o)
	if o.MetricsError == "" || o.Nodes[0].CPU != nil {
		t.Errorf("metrics error %q, node %+v", o.MetricsError, o.Nodes[0])
	}
	r.s.c.Metrics = nil
	r.get(t, "/api/overview", &o)
	if o.MetricsError == "" {
		t.Error("no metrics client: want why")
	}
}

func TestOverviewPassesRefusalsOn(t *testing.T) {
	for _, res := range []string{"nodes", "pods", "namespaces", "jobs"} {
		r := newRig(t, nil)
		forbid(r, "list", res)
		if rec := r.do(t, "GET", "/api/overview", "", true); rec.Code != 403 {
			t.Errorf("%s refused: %d %s", res, rec.Code, rec.Body)
		}
	}
}

func TestPodProblems(t *testing.T) {
	oom := corev1.ContainerStatus{Name: "app", LastTerminationState: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}
	pending := pod("ns", "p", "", corev1.PodPending)
	pending.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
		Reason: "Unschedulable", Message: "0/3 nodes"}}
	young := pod("ns", "young", "", corev1.PodPending)
	young.CreationTimestamp = metav1.NewTime(testNow)
	cases := []struct {
		name string
		pod  *corev1.Pod
		want string
	}{
		{"crash loop", pod("ns", "p", "n", corev1.PodRunning, waiting("CrashLoopBackOff")), ProblemCrashLoop},
		{"pull", pod("ns", "p", "n", corev1.PodPending, waiting("ImagePullBackOff")), ProblemImagePull},
		{"oom", pod("ns", "p", "n", corev1.PodRunning, oom), ProblemOOMKilled},
		{"unschedulable", pending, ProblemPending},
		{"young", young, ""},
		{"fine", pod("ns", "p", "n", corev1.PodRunning), ""},
	}
	for _, c := range cases {
		got := podProblems(c.pod, testNow, 5*time.Minute)
		switch {
		case c.want == "" && len(got) > 0:
			t.Errorf("%s: %+v", c.name, got)
		case c.want != "" && (len(got) != 1 || got[0].Kind != c.want):
			t.Errorf("%s: %+v, want %s", c.name, got, c.want)
		}
	}
	if got := podProblems(pending, testNow, 5*time.Minute); got[0].Reason != "Unschedulable" {
		t.Errorf("why it is pending: %+v", got)
	}
}

func TestNodeAndJobProblems(t *testing.T) {
	if _, ok := nodeProblem(node("n", corev1.ConditionTrue)); ok {
		t.Error("a Ready node")
	}
	if _, ok := nodeProblem(&corev1.Node{}); ok {
		t.Error("a node with no condition yet")
	}
	if pr, ok := jobProblem(failedJob()); !ok || pr.Reason != "BackoffLimitExceeded" {
		t.Errorf("failed job %+v", pr)
	}
	if _, ok := jobProblem(&batchv1.Job{}); ok {
		t.Error("a running job")
	}
}

func TestNamespacesAreSorted(t *testing.T) {
	r := newRig(t, []runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "zeta"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "alpha"}}})
	var names []string
	r.get(t, "/api/namespaces", &names)
	if len(names) != 2 || names[0] != "alpha" {
		t.Errorf("%v", names)
	}
	forbid(r, "list", "namespaces")
	if rec := r.do(t, "GET", "/api/namespaces", "", true); rec.Code != 403 {
		t.Errorf("refused: %d", rec.Code)
	}
}
