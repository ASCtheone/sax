package controller

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
)

func newDaemonSet(name, image string, edit func(*appsv1.DaemonSetSpec)) *appsv1.DaemonSet {
	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: appsv1.DaemonSetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}, Template: template(name, image)}}
	if edit != nil {
		edit(&ds.Spec)
	}
	return ds
}

func (c *cluster) createDS(ds *appsv1.DaemonSet) {
	c.t.Helper()
	if _, err := c.client.AppsV1().DaemonSets("default").Create(c.ctx, ds, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cluster) changeDS(name string, edit func(*appsv1.DaemonSet)) {
	c.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		ds, err := c.client.AppsV1().DaemonSets("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		edit(ds)
		_, err = c.client.AppsV1().DaemonSets("default").Update(c.ctx, ds, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *cluster) changeNode(name string, edit func(*corev1.Node)) {
	c.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		n, err := c.client.CoreV1().Nodes().Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		edit(n)
		_, err = c.client.CoreV1().Nodes().Update(c.ctx, n, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

// daemonNodes is where the DaemonSet's live pods run, "node:image", sorted.
func (c *cluster) daemonNodes(name string) []string {
	var out []string
	for _, p := range c.pods("default", map[string]string{"app": name}) {
		if p.DeletionTimestamp == nil {
			out = append(out, p.Spec.NodeName+":"+p.Spec.Containers[0].Image)
		}
	}
	slices.Sort(out)
	return out
}

func (c *cluster) daemonsOn(name string, want ...string) {
	c.t.Helper()
	c.eventually(fmt.Sprintf("%s on %v", name, want), func() (bool, string) {
		got := c.daemonNodes(name)
		return slices.Equal(got, want), fmt.Sprint(got)
	})
}

func (c *cluster) dsStatus(name string, check func(appsv1.DaemonSetStatus) bool) {
	c.t.Helper()
	c.eventually(name+" status", func() (bool, string) {
		ds, err := c.client.AppsV1().DaemonSets("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return ds.Status.ObservedGeneration == ds.Generation && check(ds.Status), fmt.Sprintf("%+v", ds.Status)
	})
}

func (c *cluster) revisions(owner string) []string {
	l, err := c.client.AppsV1().ControllerRevisions("default").List(c.ctx, metav1.ListOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	for _, cr := range l.Items {
		if ref := metav1.GetControllerOf(&cr); ref != nil && ref.Name == owner {
			out = append(out, fmt.Sprintf("%d:%s", cr.Revision, cr.Name))
		}
	}
	slices.Sort(out)
	return out
}

func TestDaemonSetPlacement(t *testing.T) {
	c := newCluster(t)
	c.kubelet()
	c.node("n2", map[string]string{"role": "edge"}, "")
	c.node("n3", nil, "", corev1.Taint{Key: "dedicated", Value: "db", Effect: corev1.TaintEffectNoSchedule})
	c.node("n4", nil, "")
	c.changeNode("n4", func(n *corev1.Node) { n.Spec.Unschedulable = true })
	c.run("one")
	c.createDS(newDaemonSet("agent", "a:1", nil))
	c.daemonsOn("agent", "n1:a:1", "n2:a:1", "n4:a:1") // n3's taint keeps it off; cordoned n4 still runs it
	c.dsStatus("agent", func(s appsv1.DaemonSetStatus) bool {
		return s.DesiredNumberScheduled == 3 && s.CurrentNumberScheduled == 3 && s.NumberReady == 3 && s.NumberAvailable == 3 && s.UpdatedNumberScheduled == 3
	})
	p := c.pods("default", map[string]string{"app": "agent"})[0]
	if !slices.ContainsFunc(p.Spec.Tolerations, func(t corev1.Toleration) bool {
		return t.Key == corev1.TaintNodeUnreachable && t.TolerationSeconds == nil
	}) ||
		p.Labels[dsHashLabel] == "" || p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchFields[0].Key != "metadata.name" {
		t.Errorf("pod %+v %v", p.Spec.Tolerations, p.Labels)
	}
	// a NoExecute taint takes its pod away; a node joins, a node goes
	c.changeNode("n4", func(n *corev1.Node) {
		n.Spec.Taints = []corev1.Taint{{Key: "drain", Effect: corev1.TaintEffectNoExecute}}
	})
	c.node("n5", nil, "")
	if err := c.client.CoreV1().Nodes().Delete(c.ctx, "n1", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.daemonsOn("agent", "n2:a:1", "n5:a:1")

	// a node selector follows node labels
	c.createDS(newDaemonSet("edge", "e:1", func(s *appsv1.DaemonSetSpec) { s.Template.Spec.NodeSelector = map[string]string{"role": "edge"} }))
	c.daemonsOn("edge", "n2:e:1")
	c.changeNode("n5", func(n *corev1.Node) { n.Labels = map[string]string{"role": "edge"} })
	c.changeNode("n2", func(n *corev1.Node) { n.Labels = nil })
	c.daemonsOn("edge", "n5:e:1")
	c.dsStatus("edge", func(s appsv1.DaemonSetStatus) bool { return s.DesiredNumberScheduled == 1 && s.NumberMisscheduled == 0 })
}

func threeNodes(t *testing.T) *cluster {
	c := newCluster(t)
	c.kubelet()
	c.node("n2", nil, "")
	c.node("n3", nil, "")
	c.run("one")
	return c
}

func TestDaemonSetRollingUpdate(t *testing.T) {
	c := threeNodes(t)
	c.createDS(newDaemonSet("agent", "a:1", nil))
	c.daemonsOn("agent", "n1:a:1", "n2:a:1", "n3:a:1")
	c.changeDS("agent", func(ds *appsv1.DaemonSet) { ds.Spec.Template.Spec.Containers[0].Image = "a:2" })
	c.daemonsOn("agent", "n1:a:2", "n2:a:2", "n3:a:2")
	c.dsStatus("agent", func(s appsv1.DaemonSetStatus) bool { return s.UpdatedNumberScheduled == 3 && s.NumberAvailable == 3 })
	revs := c.revisions("agent")
	if len(revs) != 2 || !strings.HasPrefix(revs[0], "1:agent-") || !strings.HasPrefix(revs[1], "2:agent-") {
		t.Fatalf("revisions %v", revs)
	}
	// back to a:1 as kubectl rollout undo does it, with the revision's
	// data as a patch: the revision is renumbered, not copied
	first, err := c.client.AppsV1().ControllerRevisions("default").Get(c.ctx, strings.TrimPrefix(revs[0], "1:"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.client.AppsV1().DaemonSets("default").Patch(c.ctx, "agent", types.StrategicMergePatchType, first.Data.Raw, metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	c.daemonsOn("agent", "n1:a:1", "n2:a:1", "n3:a:1")
	c.eventually("revision renumbered", func() (bool, string) {
		got := c.revisions("agent")
		return len(got) == 2 && got[1] == "3:"+strings.TrimPrefix(revs[0], "1:"), fmt.Sprint(got)
	})
	// deleting the DaemonSet takes its pods and history
	bg := metav1.DeletePropagationBackground
	if err := c.client.AppsV1().DaemonSets("default").Delete(c.ctx, "agent", metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil {
		t.Fatal(err)
	}
	c.daemonsOn("agent")
	c.eventually("history collected", func() (bool, string) { r := c.revisions("agent"); return len(r) == 0, fmt.Sprint(r) })
}

func TestDaemonSetSurge(t *testing.T) {
	c := threeNodes(t)
	zero, one := intstr.FromInt32(0), intstr.FromInt32(1)
	c.createDS(newDaemonSet("agent", "a:1", func(s *appsv1.DaemonSetSpec) {
		s.UpdateStrategy = appsv1.DaemonSetUpdateStrategy{Type: appsv1.RollingUpdateDaemonSetStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDaemonSet{MaxUnavailable: &zero, MaxSurge: &one}}
	}))
	c.daemonsOn("agent", "n1:a:1", "n2:a:1", "n3:a:1")
	c.changeDS("agent", func(ds *appsv1.DaemonSet) { ds.Spec.Template.Spec.Containers[0].Image = "a:2" })
	c.daemonsOn("agent", "n1:a:2", "n2:a:2", "n3:a:2")
}

func TestDaemonSetOnDelete(t *testing.T) {
	c := threeNodes(t)
	c.createDS(newDaemonSet("agent", "a:1", func(s *appsv1.DaemonSetSpec) {
		s.UpdateStrategy = appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}
	}))
	c.daemonsOn("agent", "n1:a:1", "n2:a:1", "n3:a:1")
	c.changeDS("agent", func(ds *appsv1.DaemonSet) { ds.Spec.Template.Spec.Containers[0].Image = "a:2" })
	c.dsStatus("agent", func(s appsv1.DaemonSetStatus) bool {
		return s.UpdatedNumberScheduled == 0 && s.DesiredNumberScheduled == 3
	})
	for _, p := range c.pods("default", map[string]string{"app": "agent"}) {
		if p.Spec.NodeName == "n2" {
			if err := c.client.CoreV1().Pods("default").Delete(c.ctx, p.Name, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	c.daemonsOn("agent", "n1:a:1", "n2:a:2", "n3:a:1")
	// a failed daemon pod is replaced
	for _, p := range c.pods("default", map[string]string{"app": "agent"}) {
		if p.Spec.NodeName == "n3" {
			c.finish(p, corev1.PodFailed)
		}
	}
	c.daemonsOn("agent", "n1:a:1", "n2:a:2", "n3:a:2")
}
