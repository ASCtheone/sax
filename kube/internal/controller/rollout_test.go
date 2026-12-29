package controller

import (
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func rolling(replicas int32, surge, unavailable intstr.IntOrString) *appsv1.Deployment {
	return &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &replicas, Strategy: appsv1.DeploymentStrategy{
		Type: appsv1.RollingUpdateDeploymentStrategyType, RollingUpdate: &appsv1.RollingUpdateDeployment{MaxSurge: &surge, MaxUnavailable: &unavailable}}}}
}

func rs(spec, available int32) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{Spec: appsv1.ReplicaSetSpec{Replicas: &spec}, Status: appsv1.ReplicaSetStatus{Replicas: spec, AvailableReplicas: available}}
}

func TestFenceposts(t *testing.T) {
	pct := intstr.FromString
	for _, c := range []struct {
		d            *appsv1.Deployment
		surge, unavl int32
	}{
		{rolling(3, pct("25%"), pct("25%")), 1, 0},
		{rolling(10, pct("25%"), pct("25%")), 3, 2},
		{rolling(4, intstr.FromInt32(0), intstr.FromInt32(0)), 0, 1},
		{rolling(2, intstr.FromInt32(1), intstr.FromInt32(5)), 1, 2},
		{rolling(2, pct("x"), pct("1%")), 0, 1},
		{&appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: ptr(int32(3)), Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}}}, 0, 0},
	} {
		if s, u := fenceposts(c.d); s != c.surge || u != c.unavl {
			t.Errorf("%v: %d, %d; want %d, %d", c.d.Spec.Strategy.RollingUpdate, s, u, c.surge, c.unavl)
		}
	}
}

// TestRollingSteps plays a rolling update of 4 replicas (surge 1,
// unavailable 1) with every pod becoming available at once, and checks
// that it never exceeds the surge or drops below minimum availability.
func TestRollingSteps(t *testing.T) {
	d := rolling(4, intstr.FromInt32(1), intstr.FromInt32(1))
	old, newRS := rs(4, 4), rs(0, 0)
	for step := 0; *newRS.Spec.Replicas < 4 || *old.Spec.Replicas > 0; step++ {
		if step > 20 {
			t.Fatalf("no end: old %d new %d", *old.Spec.Replicas, *newRS.Spec.Replicas)
		}
		n := newReplicas(d, []*appsv1.ReplicaSet{old, newRS}, *newRS.Spec.Replicas)
		newRS = rs(n, n)
		if total := *old.Spec.Replicas + *newRS.Spec.Replicas; total > 5 {
			t.Fatalf("step %d: %d pods over the surge", step, total)
		}
		down := oldScaleDown(d, newRS, []*appsv1.ReplicaSet{old})
		left := *old.Spec.Replicas - down[0]
		old = rs(left, left)
		if avail := left + n; avail < 3 {
			t.Fatalf("step %d: %d available", step, avail)
		}
	}
}

func TestOldScaleDown(t *testing.T) {
	d := rolling(4, intstr.FromInt32(1), intstr.FromInt32(0))
	// the new pods aren't available: nothing old goes
	if got := oldScaleDown(d, rs(1, 0), []*appsv1.ReplicaSet{rs(4, 4)}); got[0] != 0 {
		t.Errorf("scaled down %v while the new pod is unavailable", got)
	}
	// unhealthy old pods go first, even with the new ones unavailable
	if got := oldScaleDown(rolling(4, intstr.FromInt32(1), intstr.FromInt32(1)), rs(1, 0), []*appsv1.ReplicaSet{rs(2, 0), rs(2, 2)}); !slices.Equal(got, []int32{1, 0}) {
		// 5 pods, 3 must stay available, 1 new one isn't: 1 unhealthy old one goes
		t.Errorf("unhealthy %v", got)
	}
	if got := oldScaleDown(d, rs(1, 1), []*appsv1.ReplicaSet{rs(2, 0), rs(2, 2)}); !slices.Equal(got, []int32{1, 0}) {
		t.Errorf("unhealthy first %v", got)
	}
	if got := oldScaleDown(d, nil, []*appsv1.ReplicaSet{rs(0, 0)}); got[0] != 0 {
		t.Errorf("nothing old %v", got)
	}
	re := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: ptr(int32(3)), Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}}}
	if n := newReplicas(re, nil, 0); n != 3 {
		t.Errorf("recreate new replicas %d", n)
	}
	if n := newReplicas(d, []*appsv1.ReplicaSet{rs(6, 6)}, 6); n != 4 {
		t.Errorf("over: %d", n)
	}
}

func TestTemplateHash(t *testing.T) {
	a, b := template("x", "i"), template("x", "j")
	if templateHash(&a, nil) == templateHash(&b, nil) || templateHash(&a, nil) != templateHash(&a, ptr(int32(0)))[:0]+templateHash(&a, nil) {
		t.Error("the hash doesn't follow the template")
	}
	if templateHash(&a, nil) == templateHash(&a, ptr(int32(1))) {
		t.Error("a collision count doesn't change the hash")
	}
	withLbl := a.DeepCopy()
	withLbl.Labels[hashLabel] = "abc"
	if templateHash(withLbl, nil) != templateHash(&a, nil) || !sameTemplate(withLbl, &a) || sameTemplate(&a, &b) {
		t.Error("the hash label counts")
	}
	only := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{hashLabel: "x"}}}
	if withoutHash(&only).Labels != nil {
		t.Error("labels left")
	}
}

func TestPodRank(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(d)) }
	ready := func(since time.Duration) []corev1.PodCondition {
		return []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: at(since)}}
	}
	pods := []*corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "old-ready", CreationTimestamp: at(-time.Hour)}, Spec: corev1.PodSpec{NodeName: "n"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: ready(-time.Hour)}},
		{ObjectMeta: metav1.ObjectMeta{Name: "new-ready", CreationTimestamp: at(-time.Minute)}, Spec: corev1.PodSpec{NodeName: "n"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: ready(-time.Minute)}},
		{ObjectMeta: metav1.ObjectMeta{Name: "running", CreationTimestamp: at(-time.Minute)}, Spec: corev1.PodSpec{NodeName: "n"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		{ObjectMeta: metav1.ObjectMeta{Name: "pending"}, Spec: corev1.PodSpec{NodeName: "n"}, Status: corev1.PodStatus{Phase: corev1.PodPending}},
		{ObjectMeta: metav1.ObjectMeta{Name: "unscheduled"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		{ObjectMeta: metav1.ObjectMeta{Name: "same-old", CreationTimestamp: at(-2 * time.Hour)}, Spec: corev1.PodSpec{NodeName: "n"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	}
	slices.SortStableFunc(pods, podRank)
	var names []string
	for _, p := range pods {
		names = append(names, p.Name)
	}
	if want := []string{"unscheduled", "pending", "running", "same-old", "new-ready", "old-ready"}; !slices.Equal(names, want) {
		t.Fatalf("order %v, want %v", names, want)
	}
	if ok, wait := available(pods[4], 120, now); ok || wait <= 0 {
		t.Errorf("ready a minute, minReady 120s: %v %v", ok, wait)
	}
	if ok, _ := available(pods[5], 120, now); !ok {
		t.Error("ready an hour isn't available")
	}
	if ok, _ := available(pods[0], 0, now); ok {
		t.Error("an unready pod is available")
	}
	done := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}
	if active(done) || !active(pods[0]) {
		t.Error("active")
	}
}

func TestExpectations(t *testing.T) {
	now := time.Now()
	e := newExpectations(func() time.Time { return now })
	if !e.satisfied("a") {
		t.Fatal("nothing expected, not satisfied")
	}
	e.expect("a", 2, 1)
	e.observed("a", true)
	e.observed("b", true)
	if e.satisfied("a") {
		t.Fatal("satisfied early")
	}
	e.observed("a", true)
	e.observed("a", false)
	if !e.satisfied("a") {
		t.Fatal("not satisfied")
	}
	e.expect("a", 1, 0)
	now = now.Add(expectationsTTL + time.Second)
	if !e.satisfied("a") {
		t.Fatal("expectations don't lapse")
	}
	e.expect("a", 1, 0)
	e.forget("a")
	if !e.satisfied("a") {
		t.Fatal("forget")
	}
}

func TestConditions(t *testing.T) {
	t0, t1 := metav1.NewTime(time.Unix(0, 0)), metav1.NewTime(time.Unix(100, 0))
	st := &appsv1.DeploymentStatus{}
	setCondition(st, appsv1.DeploymentCondition{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Reason: "a", LastUpdateTime: t0, LastTransitionTime: t0})
	setCondition(st, appsv1.DeploymentCondition{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Reason: "a", LastUpdateTime: t1, LastTransitionTime: t1})
	if c := condition(st, appsv1.DeploymentAvailable); !c.LastUpdateTime.Equal(&t0) || !c.LastTransitionTime.Equal(&t0) {
		t.Errorf("unchanged condition's times moved: %+v", c)
	}
	setCondition(st, appsv1.DeploymentCondition{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Reason: "b", LastUpdateTime: t1, LastTransitionTime: t1})
	if c := condition(st, appsv1.DeploymentAvailable); !c.LastUpdateTime.Equal(&t1) || !c.LastTransitionTime.Equal(&t0) {
		t.Errorf("new reason: %+v", c)
	}
	if !madeProgress(&appsv1.DeploymentStatus{Replicas: 4}, &appsv1.DeploymentStatus{Replicas: 3}) || madeProgress(st, st) {
		t.Error("madeProgress")
	}
}
