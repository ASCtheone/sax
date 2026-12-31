package controller

import (
	"fmt"
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
)

func newStatefulSet(name string, replicas int32, image string, edit func(*appsv1.StatefulSetSpec)) *appsv1.StatefulSet {
	s := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: appsv1.StatefulSetSpec{Replicas: &replicas, ServiceName: name,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}, Template: template(name, image)}}
	if edit != nil {
		edit(&s.Spec)
	}
	return s
}

func (c *cluster) changeSTS(name string, edit func(*appsv1.StatefulSet)) {
	c.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		s, err := c.client.AppsV1().StatefulSets("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		edit(s)
		_, err = c.client.AppsV1().StatefulSets("default").Update(c.ctx, s, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

// members is the set's live pods, "name:image", by name.
func (c *cluster) members(name string) []string {
	var out []string
	for _, p := range c.pods("default", map[string]string{"app": name}) {
		if p.DeletionTimestamp == nil {
			out = append(out, p.Name+":"+p.Spec.Containers[0].Image)
		}
	}
	slices.Sort(out)
	return out
}

func (c *cluster) membersAre(name string, want ...string) {
	c.t.Helper()
	c.eventually(fmt.Sprintf("%s is %v", name, want), func() (bool, string) {
		got := c.members(name)
		return slices.Equal(got, want), fmt.Sprint(got)
	})
}

func (c *cluster) stsStatus(name string, check func(appsv1.StatefulSetStatus) bool) {
	c.t.Helper()
	c.eventually(name+" status", func() (bool, string) {
		s, err := c.client.AppsV1().StatefulSets("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return s.Status.ObservedGeneration == s.Generation && check(s.Status), fmt.Sprintf("%+v", s.Status)
	})
}

// manualKubelet runs pods only when told: the test sees each step of an
// ordered rollout.
func (c *cluster) ready(name string) {
	c.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		p, err := c.client.CoreV1().Pods("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		p.Status.Phase = corev1.PodRunning
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now()}}
		_, err = c.client.CoreV1().Pods("default").UpdateStatus(c.ctx, p, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

func TestStatefulSetOrdered(t *testing.T) {
	c := newCluster(t)
	c.node("n1", nil, "") // no kubelet: pods become ready when the test says
	c.run("one")
	if _, err := c.client.AppsV1().StatefulSets("default").Create(c.ctx, newStatefulSet("db", 3, "pg:1", nil), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.membersAre("db", "db-0:pg:1")
	time.Sleep(200 * time.Millisecond)
	if got := c.members("db"); len(got) != 1 {
		t.Fatalf("db-1 before db-0 was ready: %v", got)
	}
	p := c.pods("default", map[string]string{"app": "db"})[0]
	if p.Spec.Hostname != "db-0" || p.Spec.Subdomain != "db" || p.Labels[appsv1.StatefulSetPodNameLabel] != "db-0" || p.Labels[appsv1.PodIndexLabel] != "0" ||
		p.Labels[revisionLabel] == "" {
		t.Fatalf("pod %s %s %v", p.Spec.Hostname, p.Spec.Subdomain, p.Labels)
	}
	c.ready("db-0")
	c.membersAre("db", "db-0:pg:1", "db-1:pg:1")
	c.ready("db-1")
	c.membersAre("db", "db-0:pg:1", "db-1:pg:1", "db-2:pg:1")
	c.ready("db-2")
	c.stsStatus("db", func(s appsv1.StatefulSetStatus) bool {
		return s.Replicas == 3 && s.ReadyReplicas == 3 && s.AvailableReplicas == 3 && s.CurrentRevision == s.UpdateRevision && s.CurrentReplicas == 3
	})
}

func TestStatefulSetScaleAndUpdate(t *testing.T) {
	c := newCluster(t)
	c.kubelet()
	c.run("one")
	if _, err := c.client.AppsV1().StatefulSets("default").Create(c.ctx, newStatefulSet("db", 3, "pg:1", nil), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.membersAre("db", "db-0:pg:1", "db-1:pg:1", "db-2:pg:1")
	c.stsStatus("db", func(s appsv1.StatefulSetStatus) bool { return s.ReadyReplicas == 3 })
	// a partition holds the low ordinals on the old template
	c.changeSTS("db", func(s *appsv1.StatefulSet) {
		s.Spec.Template.Spec.Containers[0].Image = "pg:2"
		s.Spec.UpdateStrategy.RollingUpdate.Partition = ptr(int32(2))
	})
	c.membersAre("db", "db-0:pg:1", "db-1:pg:1", "db-2:pg:2")
	c.stsStatus("db", func(s appsv1.StatefulSetStatus) bool {
		return s.UpdatedReplicas == 1 && s.CurrentReplicas == 2 && s.CurrentRevision != s.UpdateRevision
	})
	c.changeSTS("db", func(s *appsv1.StatefulSet) { s.Spec.UpdateStrategy.RollingUpdate.Partition = ptr(int32(0)) })
	c.membersAre("db", "db-0:pg:2", "db-1:pg:2", "db-2:pg:2")
	c.stsStatus("db", func(s appsv1.StatefulSetStatus) bool {
		return s.UpdatedReplicas == 3 && s.CurrentReplicas == 3 && s.CurrentRevision == s.UpdateRevision
	})
	// down, highest first, then up again
	c.changeSTS("db", func(s *appsv1.StatefulSet) { s.Spec.Replicas = ptr(int32(1)) })
	c.membersAre("db", "db-0:pg:2")
	c.changeSTS("db", func(s *appsv1.StatefulSet) { s.Spec.Replicas = ptr(int32(2)) })
	c.membersAre("db", "db-0:pg:2", "db-1:pg:2")
	// a deleted pod comes back under its name; rollout undo's patch rolls back
	if err := c.client.CoreV1().Pods("default").Delete(c.ctx, "db-0", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.membersAre("db", "db-0:pg:2", "db-1:pg:2")
	revs := c.revisions("db")
	if len(revs) != 2 {
		t.Fatalf("revisions %v", revs)
	}
	first, err := c.client.AppsV1().ControllerRevisions("default").Get(c.ctx, revs[0][2:], metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.client.AppsV1().StatefulSets("default").Patch(c.ctx, "db", types.StrategicMergePatchType, first.Data.Raw, metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	c.membersAre("db", "db-0:pg:1", "db-1:pg:1")
	// deleting the set takes its pods
	bg := metav1.DeletePropagationBackground
	if err := c.client.AppsV1().StatefulSets("default").Delete(c.ctx, "db", metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil {
		t.Fatal(err)
	}
	c.membersAre("db")
}

func TestStatefulSetParallelAndOnDelete(t *testing.T) {
	c := newCluster(t)
	c.node("n1", nil, "")
	c.run("one")
	if _, err := c.client.AppsV1().StatefulSets("default").Create(c.ctx, newStatefulSet("web", 3, "w:1", func(s *appsv1.StatefulSetSpec) {
		s.PodManagementPolicy = appsv1.ParallelPodManagement
		s.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}
		s.Ordinals = &appsv1.StatefulSetOrdinals{Start: 5}
	}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.membersAre("web", "web-5:w:1", "web-6:w:1", "web-7:w:1") // all at once, none ready
	c.changeSTS("web", func(s *appsv1.StatefulSet) { s.Spec.Template.Spec.Containers[0].Image = "w:2" })
	time.Sleep(200 * time.Millisecond)
	if got := c.members("web"); !slices.Equal(got, []string{"web-5:w:1", "web-6:w:1", "web-7:w:1"}) {
		t.Fatalf("OnDelete replaced pods: %v", got)
	}
	if err := c.client.CoreV1().Pods("default").Delete(c.ctx, "web-6", metav1.DeleteOptions{GracePeriodSeconds: ptr(int64(0))}); err != nil {
		t.Fatal(err)
	}
	c.membersAre("web", "web-5:w:1", "web-6:w:2", "web-7:w:1")
	// a failed member is replaced
	c.finish(c.pods("default", map[string]string{"app": "web", appsv1.StatefulSetPodNameLabel: "web-5"})[0], corev1.PodFailed)
	c.membersAre("web", "web-5:w:2", "web-6:w:2", "web-7:w:1")
}

func TestOrdinal(t *testing.T) {
	for pod, want := range map[string]int{"db-0": 0, "db-12": 12, "db-": -1, "db-01": -1, "db-x": -1, "dbx-1": -1, "db-1-2": -1, "db--1": -1} {
		if got := ordinal("db", pod); got != want {
			t.Errorf("%s: %d, want %d", pod, got, want)
		}
	}
}

func TestStatefulSetPodReplacedInOneUpdate(t *testing.T) {
	c := &statefulSets{exp: newExpectations(time.Now)}
	c.loop = newLoop("statefulset", func(string, ...any) {}, nil)
	yes := true
	pod := func(uid string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "db-1", UID: types.UID(uid),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "db", Controller: &yes}}}}
	}
	c.exp.expect("default/db", 1, 1)
	c.podReplaced(pod("a"), pod("a"))
	if c.exp.satisfied("default/db") {
		t.Fatal("a plain update satisfied the expectations")
	}
	c.podReplaced(pod("a"), pod("b"))
	if !c.exp.satisfied("default/db") {
		t.Fatal("a pod replaced under its name, seen as one update, left the expectations waiting")
	}
}
