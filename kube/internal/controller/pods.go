package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// active is whether a pod counts toward its owner's replicas: it isn't
// finished or going.
func active(p *corev1.Pod) bool {
	return p.DeletionTimestamp == nil && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed
}

// readySince is when the pod became ready, and whether it is.
func readySince(p *corev1.Pod) (time.Time, bool) {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.LastTransitionTime.Time, c.Status == corev1.ConditionTrue
		}
	}
	return time.Time{}, false
}

// available is whether the pod has been ready for minReady seconds, and if
// not but ready, how long until it is.
func available(p *corev1.Pod, minReady int32, now time.Time) (bool, time.Duration) {
	since, ok := readySince(p)
	if !ok {
		return false, 0
	}
	wait := since.Add(time.Duration(minReady) * time.Second).Sub(now)
	if minReady == 0 || wait <= 0 {
		return true, 0
	}
	return false, wait
}

// podRank orders pods for deletion, the first to go first: unscheduled
// before scheduled, pending before running, not ready before ready,
// ready for less time before longer, newer before older.
func podRank(a, b *corev1.Pod) int {
	if x, y := a.Spec.NodeName == "", b.Spec.NodeName == ""; x != y {
		return boolFirst(x)
	}
	phase := map[corev1.PodPhase]int{corev1.PodPending: 0, corev1.PodUnknown: 1, corev1.PodRunning: 2}
	if x, y := phase[a.Status.Phase], phase[b.Status.Phase]; x != y {
		return x - y
	}
	at, ar := readySince(a)
	bt, br := readySince(b)
	if ar != br {
		return boolFirst(!ar)
	}
	if ar && !at.Equal(bt) {
		return bt.Compare(at)
	}
	return b.CreationTimestamp.Compare(a.CreationTimestamp.Time)
}

// boolFirst sorts the true side first.
func boolFirst(first bool) int {
	if first {
		return -1
	}
	return 1
}

// patcher patches an object of one kind, by name, in a namespace.
type patcher func(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, sub ...string) (metav1.Object, error)

// fresh reads the owner from the server, past the cache.
type fresh func(ctx context.Context) (metav1.Object, error)

// claim is the objects owner controls, of the candidates (the owner's
// namespace's): those it controls whose labels it still selects, and
// orphans it selects, which it adopts; it releases those it controls but
// no longer selects. Objects other controllers control are left alone.
// Before it adopts, it checks with the server that the owner is still
// there and not going: a cache can be behind a delete that orphaned them.
func claim[T metav1.Object](ctx context.Context, owner metav1.Object, gvk schema.GroupVersionKind, sel labels.Selector,
	candidates []T, patch patcher, get fresh) ([]T, error) {
	var mine []T
	var errs []error
	checked, canAdopt := false, false
	adoptable := func() bool {
		if !checked {
			checked = true
			cur, err := get(ctx)
			canAdopt = err == nil && cur.GetUID() == owner.GetUID() && cur.GetDeletionTimestamp() == nil
		}
		return canAdopt
	}
	for _, c := range candidates {
		ref := metav1.GetControllerOfNoCopy(c)
		selected := sel.Matches(labels.Set(c.GetLabels()))
		switch {
		case ref != nil && ref.UID != owner.GetUID():
		case ref != nil && selected:
			mine = append(mine, c)
		case ref != nil: // release it
			if err := patchOwners(ctx, c, patch, slices.DeleteFunc(slices.Clone(c.GetOwnerReferences()),
				func(r metav1.OwnerReference) bool { return r.UID == owner.GetUID() })); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		case selected && c.GetDeletionTimestamp() == nil && owner.GetDeletionTimestamp() == nil && adoptable(): // adopt it
			if err := patchOwners(ctx, c, patch, append(slices.Clone(c.GetOwnerReferences()), ownerRef(owner, gvk))); err == nil {
				mine = append(mine, c)
			} else if !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return mine, fmt.Errorf("claim: %v", errs)
	}
	return mine, nil
}

// patchOwners sets obj's owner references, if it is still the object the
// cache has (its UID): as Kubernetes does, not its resourceVersion, so a
// status write by another controller doesn't hold an adoption up.
func patchOwners(ctx context.Context, obj metav1.Object, patch patcher, refs []metav1.OwnerReference) error {
	if refs == nil {
		refs = []metav1.OwnerReference{}
	}
	data, err := json.Marshal(map[string]any{"metadata": map[string]any{"ownerReferences": refs, "uid": obj.GetUID()}})
	if err != nil {
		return err
	}
	_, err = patch(ctx, obj.GetName(), types.MergePatchType, data, metav1.PatchOptions{})
	return err
}
