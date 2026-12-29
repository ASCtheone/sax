package controller

import (
	"encoding/json"
	"hash/fnv"
	"slices"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/rand"
)

// Kubernetes' names for what the deployment controller writes.
const (
	hashLabel          = appsv1.DefaultDeploymentUniqueLabelKey // pod-template-hash
	revisionAnnotation = "deployment.kubernetes.io/revision"
	historyAnnotation  = "deployment.kubernetes.io/revision-history"
	desiredAnnotation  = "deployment.kubernetes.io/desired-replicas"
	maxAnnotation      = "deployment.kubernetes.io/max-replicas"
	changeCause        = "kubernetes.io/change-cause"
	lastApplied        = corev1.LastAppliedConfigAnnotation
)

// templateHash names a template's ReplicaSet: a hash of the template
// (without the hash label) and the deployment's collision count.
func templateHash(t *corev1.PodTemplateSpec, collisions *int32) string {
	t = withoutHash(t)
	b, _ := json.Marshal(t) // a PodTemplateSpec always marshals
	h := fnv.New32a()
	h.Write(b)
	if collisions != nil {
		h.Write([]byte(strconv.Itoa(int(*collisions))))
	}
	return rand.SafeEncodeString(strconv.FormatUint(uint64(h.Sum32()), 10))
}

func withoutHash(t *corev1.PodTemplateSpec) *corev1.PodTemplateSpec {
	t = t.DeepCopy()
	delete(t.Labels, hashLabel)
	if len(t.Labels) == 0 {
		t.Labels = nil
	}
	return t
}

// sameTemplate is whether a ReplicaSet's template is the deployment's.
func sameTemplate(rs, d *corev1.PodTemplateSpec) bool {
	return apiequality.Semantic.DeepEqual(withoutHash(rs), withoutHash(d))
}

// revision is a ReplicaSet's revision annotation, 0 without one.
func revision(rs *appsv1.ReplicaSet) int64 {
	n, _ := strconv.ParseInt(rs.Annotations[revisionAnnotation], 10, 64)
	return n
}

func maxRevision(rss []*appsv1.ReplicaSet) int64 {
	var m int64
	for _, rs := range rss {
		m = max(m, revision(rs))
	}
	return m
}

// fenceposts are a rolling update's maxSurge and maxUnavailable as pod
// counts: surge rounds up, unavailability down, and they aren't both 0.
func fenceposts(d *appsv1.Deployment) (surge, unavailable int32) {
	if d.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType || d.Spec.Strategy.RollingUpdate == nil {
		return 0, 0
	}
	n := int(*d.Spec.Replicas)
	ru := d.Spec.Strategy.RollingUpdate
	s, err1 := intstr.GetScaledValueFromIntOrPercent(intstr.ValueOrDefault(ru.MaxSurge, intstr.FromInt32(0)), n, true)
	u, err2 := intstr.GetScaledValueFromIntOrPercent(intstr.ValueOrDefault(ru.MaxUnavailable, intstr.FromInt32(0)), n, false)
	if err1 != nil || err2 != nil {
		return 0, 1
	}
	if u > n {
		u = n
	}
	if s == 0 && u == 0 {
		u = 1
	}
	return int32(s), int32(u)
}

func specReplicas(rss []*appsv1.ReplicaSet) int32 {
	var n int32
	for _, rs := range rss {
		if rs != nil {
			n += *rs.Spec.Replicas
		}
	}
	return n
}

func availableReplicas(rss []*appsv1.ReplicaSet) int32 {
	var n int32
	for _, rs := range rss {
		if rs != nil {
			n += rs.Status.AvailableReplicas
		}
	}
	return n
}

// newReplicas is what a rolling update scales the new ReplicaSet to now
// (current: its replicas so far): up toward the deployment's replicas, as
// far as the surge allows over all the ReplicaSets.
func newReplicas(d *appsv1.Deployment, all []*appsv1.ReplicaSet, current int32) int32 {
	want := *d.Spec.Replicas
	if d.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType {
		return want
	}
	if current >= want {
		return want
	}
	surge, _ := fenceposts(d)
	room := want + surge - specReplicas(all)
	if room <= 0 {
		return current
	}
	return current + min(room, want-current)
}

// oldScaleDown is how far a rolling update scales each old ReplicaSet
// down now (in old's order; old is sorted oldest first): first pods that
// aren't available, as far as minimum availability allows counting the
// new ReplicaSet's unavailable ones, then available ones down to it.
func oldScaleDown(d *appsv1.Deployment, newRS *appsv1.ReplicaSet, old []*appsv1.ReplicaSet) []int32 {
	down := make([]int32, len(old))
	if specReplicas(old) == 0 {
		return down
	}
	_, unavailable := fenceposts(d)
	minAvailable := *d.Spec.Replicas - unavailable
	var newUnavailable int32
	if newRS != nil {
		newUnavailable = max(0, *newRS.Spec.Replicas-newRS.Status.AvailableReplicas)
	}
	all := append(slices.Clone(old), newRS)
	budget := specReplicas(all) - minAvailable - newUnavailable
	for i, rs := range old {
		if budget <= 0 {
			break
		}
		unhealthy := *rs.Spec.Replicas - rs.Status.AvailableReplicas
		if unhealthy <= 0 {
			continue
		}
		down[i] = min(unhealthy, budget)
		budget -= down[i]
	}
	budget = availableReplicas(all) - minAvailable
	for i, rs := range old {
		if budget <= 0 {
			break
		}
		n := min(*rs.Spec.Replicas-down[i], budget)
		if n > 0 {
			down[i] += n
			budget -= n
		}
	}
	return down
}
