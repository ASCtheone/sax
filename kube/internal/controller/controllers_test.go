package controller

import (
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDeploymentRollsOut(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.kubelet()
	d := newDeployment("web", 3, "nginx:1")
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	done := func(image string) func() (bool, string) {
		return func() (bool, string) {
			d := c.deployment("default", "web")
			pc := condition(&d.Status, appsv1.DeploymentProgressing)
			pods := c.pods("default", map[string]string{"app": "web"})
			ok := pc != nil && pc.Reason == reasonComplete && d.Status.AvailableReplicas == 3 && len(pods) == 3
			for _, p := range pods {
				ok = ok && p.Spec.Containers[0].Image == image
			}
			return ok, fmt.Sprintf("status %+v, %d pods", d.Status, len(pods))
		}
	}
	c.eventually("the first rollout", done("nginx:1"))
	d = c.deployment("default", "web")
	if d.Annotations[revisionAnnotation] != "1" {
		t.Fatalf("revision %v", d.Annotations)
	}
	rss := c.replicaSets("default")
	if len(rss) != 1 || rss[0].Labels[hashLabel] == "" || rss[0].Name != "web-"+rss[0].Labels[hashLabel] || *rss[0].Spec.Replicas != 3 {
		t.Fatalf("replicasets %+v", rss)
	}
	for _, p := range c.pods("default", nil) {
		if ref := metav1.GetControllerOf(&p); ref == nil || ref.Name != rss[0].Name {
			t.Fatalf("pod %s's owner %v", p.Name, p.OwnerReferences)
		}
	}
	// a new image: a second ReplicaSet, the first scaled to 0
	c.change("default", "web", func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Containers[0].Image = "nginx:2"
		d.Annotations[changeCause] = "to 2"
	})
	c.eventually("the second rollout", done("nginx:2"))
	rss = c.replicaSets("default")
	byRev := map[string]appsv1.ReplicaSet{}
	for _, rs := range rss {
		byRev[rs.Annotations[revisionAnnotation]] = rs
	}
	if len(rss) != 2 || *byRev["1"].Spec.Replicas != 0 || *byRev["2"].Spec.Replicas != 3 || byRev["2"].Annotations[changeCause] != "to 2" {
		t.Fatalf("replicasets after the update: %+v", rss)
	}
	// back to the first template (kubectl rollout undo): its ReplicaSet
	// comes forward as revision 3
	c.change("default", "web", func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Containers[0].Image = "nginx:1"
	})
	c.eventually("the rollback", done("nginx:1"))
	first, err := c.client.AppsV1().ReplicaSets("default").Get(c.ctx, byRev["1"].Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Annotations[revisionAnnotation] != "3" || first.Annotations[historyAnnotation] != "1" || c.deployment("default", "web").Annotations[revisionAnnotation] != "3" {
		t.Fatalf("rolled back %v", first.Annotations)
	}
	// scale down
	c.change("default", "web", func(d *appsv1.Deployment) {
		d.Spec.Replicas = ptr(int32(1))
	})
	c.eventually("scaled to 1", func() (bool, string) {
		d := c.deployment("default", "web")
		n := len(c.pods("default", nil))
		return n == 1 && d.Status.Replicas == 1 && d.Status.ObservedGeneration == d.Generation, fmt.Sprintf("%d pods, %+v", n, d.Status)
	})
	// deleting it deletes its ReplicaSets and their pods
	if err := c.client.AppsV1().Deployments("default").Delete(c.ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("garbage collected", func() (bool, string) {
		rss, pods := c.replicaSets("default"), c.pods("default", nil)
		return len(rss) == 0 && len(pods) == 0, fmt.Sprintf("%d replicasets, %d pods", len(rss), len(pods))
	})
}

func TestRecreate(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.kubelet()
	d := newDeployment("db", 2, "pg:1")
	d.Spec.Strategy.Type = appsv1.RecreateDeploymentStrategyType
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("running", func() (bool, string) {
		d := c.deployment("default", "db")
		return d.Status.AvailableReplicas == 2, fmt.Sprintf("%+v", d.Status)
	})
	c.change("default", "db", func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Containers[0].Image = "pg:2"
	})
	c.eventually("recreated", func() (bool, string) {
		pods := c.pods("default", nil)
		d := c.deployment("default", "db")
		ok := len(pods) == 2 && d.Status.UpdatedReplicas == 2 && d.Status.AvailableReplicas == 2
		for _, p := range pods {
			ok = ok && p.Spec.Containers[0].Image == "pg:2"
		}
		return ok, fmt.Sprintf("%d pods, %+v", len(pods), d.Status)
	})
}

func TestReplicaSetAdoptsAndOrphans(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	// an orphan pod the ReplicaSet selects: adopted, so one more is made
	orphan := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "stray", Labels: map[string]string{"app": "rs"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "i"}}}}
	if _, err := c.client.CoreV1().Pods("default").Create(c.ctx, orphan, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "rs"}, Spec: appsv1.ReplicaSetSpec{
		Replicas: ptr(int32(2)), Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "rs"}}, Template: template("rs", "i")}}
	if _, err := c.client.AppsV1().ReplicaSets("default").Create(c.ctx, rs, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("adopted", func() (bool, string) {
		pods := c.pods("default", nil)
		owned := 0
		for _, p := range pods {
			if metav1.GetControllerOf(&p) != nil {
				owned++
			}
		}
		rs, _ := c.client.AppsV1().ReplicaSets("default").Get(c.ctx, "rs", metav1.GetOptions{})
		return len(pods) == 2 && owned == 2 && rs.Status.Replicas == 2, fmt.Sprintf("%d pods, %d owned", len(pods), owned)
	})
	// a pod relabeled out of the selector is released, and replaced
	p, err := c.client.CoreV1().Pods("default").Get(c.ctx, "stray", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p.Labels = map[string]string{"app": "elsewhere"}
	if _, err := c.client.CoreV1().Pods("default").Update(c.ctx, p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("released", func() (bool, string) {
		p, _ := c.client.CoreV1().Pods("default").Get(c.ctx, "stray", metav1.GetOptions{})
		n := len(c.pods("default", map[string]string{"app": "rs"}))
		return len(p.OwnerReferences) == 0 && n == 2, fmt.Sprintf("refs %v, %d selected", p.OwnerReferences, n)
	})
	// deleted with --cascade=orphan: its pods stay, without an owner
	orphanPolicy := metav1.DeletePropagationOrphan
	if err := c.client.AppsV1().ReplicaSets("default").Delete(c.ctx, "rs", metav1.DeleteOptions{PropagationPolicy: &orphanPolicy}); err != nil {
		t.Fatal(err)
	}
	// (a pod the ReplicaSet made as it went is collected: its owner is gone)
	c.eventually("orphaned", func() (bool, string) {
		pods := c.pods("default", map[string]string{"app": "rs"})
		ok := len(pods) == 2
		var refs []string
		for _, p := range pods {
			ok = ok && len(p.OwnerReferences) == 0
			refs = append(refs, fmt.Sprint(p.Name, p.OwnerReferences))
		}
		return ok, fmt.Sprint(refs)
	})
}

func TestPausedAndTimedOut(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	// no kubelet: nothing becomes available, so the rollout times out
	d := newDeployment("slow", 2, "i")
	d.Spec.ProgressDeadlineSeconds = ptr(int32(1))
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("timed out", func() (bool, string) {
		d := c.deployment("default", "slow")
		pc := condition(&d.Status, appsv1.DeploymentProgressing)
		ac := condition(&d.Status, appsv1.DeploymentAvailable)
		return pc != nil && pc.Reason == reasonTimedOut && pc.Status == corev1.ConditionFalse && ac != nil && ac.Status == corev1.ConditionFalse,
			fmt.Sprintf("%+v", d.Status.Conditions)
	})
	// paused: a template change makes no ReplicaSet, a scale still scales
	c.change("default", "slow", func(d *appsv1.Deployment) {
		d.Spec.Paused = true
		d.Spec.Replicas = ptr(int32(3))
		d.Spec.Template.Spec.Containers[0].Image = "j"
	})
	c.eventually("paused", func() (bool, string) {
		d := c.deployment("default", "slow")
		pc := condition(&d.Status, appsv1.DeploymentProgressing)
		rss, pods := c.replicaSets("default"), c.pods("default", nil)
		return pc != nil && pc.Reason == reasonPaused && len(rss) == 1 && len(pods) == 3,
			fmt.Sprintf("%v, %d replicasets, %d pods", pc, len(rss), len(pods))
	})
	c.change("default", "slow", func(d *appsv1.Deployment) {
		d.Spec.Paused = false
	})
	c.eventually("resumed", func() (bool, string) {
		rss := c.replicaSets("default")
		return len(rss) == 2, fmt.Sprintf("%d replicasets", len(rss))
	})
}

func TestOneLeader(t *testing.T) {
	c := newCluster(t)
	stop := c.run("one")
	c.eventually("one leads", func() (bool, string) {
		l, err := c.client.CoordinationV1().Leases("kube-system").Get(c.ctx, LeaseName, metav1.GetOptions{})
		return err == nil && *l.Spec.HolderIdentity == "one", fmt.Sprint(err)
	})
	c.run("two")
	stop() // releases the lease: two takes over
	c.eventually("two leads", func() (bool, string) {
		l, err := c.client.CoordinationV1().Leases("kube-system").Get(c.ctx, LeaseName, metav1.GetOptions{})
		return err == nil && *l.Spec.HolderIdentity == "two", fmt.Sprint(err)
	})
	if err := Run(c.ctx, c.client, Options{}); err == nil {
		t.Fatal("no identity: no error")
	}
}
