package controller

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Kubernetes' reasons for a deployment's conditions.
const (
	reasonAvailable     = "MinimumReplicasAvailable"
	reasonUnavailable   = "MinimumReplicasUnavailable"
	reasonComplete      = "NewReplicaSetAvailable"
	reasonTimedOut      = "ProgressDeadlineExceeded"
	reasonPaused        = "DeploymentPaused"
	reasonResumed       = "DeploymentResumed"
	reasonRSUpdated     = "ReplicaSetUpdated"
	reasonRSCreated     = "NewReplicaSetCreated"
	reasonFoundNewRS    = "FoundNewReplicaSet"
	progressingRequeued = 5 * time.Second
)

// status is the deployment's counts over its ReplicaSets.
func (r *rollout) status() appsv1.DeploymentStatus {
	all := r.all()
	st := appsv1.DeploymentStatus{ObservedGeneration: r.d.Generation, CollisionCount: r.d.Status.CollisionCount}
	for _, rs := range all {
		st.Replicas += rs.Status.Replicas
		st.ReadyReplicas += rs.Status.ReadyReplicas
		st.AvailableReplicas += rs.Status.AvailableReplicas
	}
	if r.newRS != nil {
		st.UpdatedReplicas = r.newRS.Status.Replicas
	}
	st.UnavailableReplicas = max(0, specReplicas(all)-st.AvailableReplicas)
	return st
}

// complete is whether the rollout is done: every replica updated and
// available, and no old ones left.
func complete(d *appsv1.Deployment, st *appsv1.DeploymentStatus) bool {
	n := *d.Spec.Replicas
	return st.UpdatedReplicas == n && st.Replicas == n && st.AvailableReplicas == n && st.ObservedGeneration >= d.Generation
}

func condition(st *appsv1.DeploymentStatus, t appsv1.DeploymentConditionType) *appsv1.DeploymentCondition {
	for i := range st.Conditions {
		if st.Conditions[i].Type == t {
			return &st.Conditions[i]
		}
	}
	return nil
}

// setCondition sets c, keeping its transition time if the status didn't
// change, and its update time if nothing did.
func setCondition(st *appsv1.DeploymentStatus, c appsv1.DeploymentCondition) {
	if old := condition(st, c.Type); old != nil {
		if old.Status == c.Status {
			c.LastTransitionTime = old.LastTransitionTime
			if old.Reason == c.Reason && old.Message == c.Message {
				c.LastUpdateTime = old.LastUpdateTime
			}
		}
		*old = c
		return
	}
	st.Conditions = append(st.Conditions, c)
}

// updateStatus writes the deployment's status with its Available and
// Progressing conditions, if it changed; a rollout that made no progress
// for progressDeadlineSeconds has timed out.
func (r *rollout) updateStatus(ctx context.Context) error {
	now := metav1.NewTime(r.c.now().Truncate(time.Second))
	st := r.status()
	st.Conditions = append([]appsv1.DeploymentCondition(nil), r.d.Status.Conditions...)
	_, unavailable := fenceposts(r.d)
	avail := appsv1.DeploymentCondition{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Reason: reasonAvailable,
		Message: "Deployment has minimum availability.", LastUpdateTime: now, LastTransitionTime: now}
	if st.AvailableReplicas < *r.d.Spec.Replicas-unavailable {
		avail.Status, avail.Reason, avail.Message = corev1.ConditionFalse, reasonUnavailable, "Deployment does not have minimum availability."
	}
	setCondition(&st, avail)
	r.progressing(&st, now)
	if apiequality.Semantic.DeepEqual(st, r.d.Status) {
		return nil
	}
	d := r.d.DeepCopy()
	d.Status = st
	_, err := r.c.client.AppsV1().Deployments(d.Namespace).UpdateStatus(ctx, d, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// progressing sets the Progressing condition.
func (r *rollout) progressing(st *appsv1.DeploymentStatus, now metav1.Time) {
	if r.d.Spec.ProgressDeadlineSeconds == nil {
		return
	}
	name := ""
	if r.newRS != nil {
		name = r.newRS.Name
	}
	c := appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, LastUpdateTime: now, LastTransitionTime: now}
	old := condition(&r.d.Status, appsv1.DeploymentProgressing)
	switch {
	case r.d.Spec.Paused:
		c.Status, c.Reason, c.Message = corev1.ConditionUnknown, reasonPaused, "Deployment is paused"
	case old != nil && old.Reason == reasonPaused:
		c.Reason, c.Message = reasonResumed, "Deployment is resumed"
	case complete(r.d, st):
		c.Reason, c.Message = reasonComplete, fmt.Sprintf("ReplicaSet %q has successfully progressed.", name)
	// a finished rollout starting again (a scale) is progress, not a timeout
	case r.progress != "" || old == nil || old.Reason == reasonComplete || madeProgress(&r.d.Status, st):
		c.Reason = r.progress
		switch {
		case c.Reason == reasonRSCreated:
			c.Message = fmt.Sprintf("Created new replica set %q", name)
		case c.Reason == "" && old == nil && r.newRS != nil:
			c.Reason, c.Message = reasonFoundNewRS, fmt.Sprintf("Found new replica set %q", name)
		default:
			c.Reason, c.Message = reasonRSUpdated, fmt.Sprintf("ReplicaSet %q is progressing.", name)
		}
	default:
		// no progress: time out past the deadline
		c = *old
		deadline := old.LastUpdateTime.Add(time.Duration(*r.d.Spec.ProgressDeadlineSeconds) * time.Second)
		if c.Status == corev1.ConditionTrue && !now.Time.Before(deadline) {
			c.Status, c.Reason, c.Message = corev1.ConditionFalse, reasonTimedOut,
				fmt.Sprintf("ReplicaSet %q has timed out progressing.", name)
			c.LastUpdateTime, c.LastTransitionTime = now, now
		} else if c.Status == corev1.ConditionTrue {
			r.c.q.AddAfter(key(r.d), deadline.Sub(now.Time)+progressingRequeued)
		}
	}
	setCondition(st, c)
}

// madeProgress is whether the counts moved toward a finished rollout.
func madeProgress(old, st *appsv1.DeploymentStatus) bool {
	return st.UpdatedReplicas > old.UpdatedReplicas || st.ReadyReplicas > old.ReadyReplicas ||
		st.AvailableReplicas > old.AvailableReplicas || st.Replicas < old.Replicas
}
