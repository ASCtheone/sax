package apiserver

import (
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/asc/sax/kube/internal/store"
)

// An object with finalizers (metadata.finalizers) isn't removed by a
// delete: it is marked deleting (deletionTimestamp, a grace period of 0)
// and removed once a write takes its last finalizer off, as in Kubernetes.

// holdForFinalizers marks cur (stored at kv) deleting if it has
// finalizers: the marked object, or nil when it can go now.
func (s *Server) holdForFinalizers(t target, key string, cur runtime.Object, kv store.KeyValue) (runtime.Object, error) {
	m, _ := meta.Accessor(cur)
	if t.res == s.crdResource() || !heldBy(m.GetFinalizers()) {
		return nil, nil // a CRD's cleanup is the server's, done already
	}
	// a delete that gets here has no grace left (a pod's node deletes it
	// with 0 once it stopped it)
	if g := m.GetDeletionGracePeriodSeconds(); m.GetDeletionTimestamp() != nil && g != nil && *g == 0 {
		return cur, nil
	}
	if m.GetDeletionTimestamp() == nil {
		now := metav1.NewTime(s.now().Truncate(1e9))
		m.SetDeletionTimestamp(&now)
	}
	zero := int64(0)
	m.SetDeletionGracePeriodSeconds(&zero)
	data, err := t.res.encode(cur)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	kv, err = s.st.Update(key, data, kv.ModRevision)
	if err != nil {
		return nil, err // a conflict: the caller tries again
	}
	return t.res.decodeStored(kv)
}

// finalized is whether a write took the last finalizer off an object
// marked deleting with no grace left: it goes then.
func finalized(old, obj runtime.Object) bool {
	om, err1 := meta.Accessor(old)
	m, err2 := meta.Accessor(obj)
	if err1 != nil || err2 != nil || m.GetDeletionTimestamp() == nil || heldBy(m.GetFinalizers()) || !heldBy(om.GetFinalizers()) {
		return false
	}
	g := m.GetDeletionGracePeriodSeconds()
	return g == nil || *g == 0
}

// removeFinalized removes an object a write finalized, stored at kv;
// then its namespace, if that is terminating, goes on emptying.
func (s *Server) removeFinalized(t target, kv store.KeyValue) {
	if _, err := s.st.Delete(kv.Key, kv.ModRevision); err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrConflict) {
		return
	}
	if ns := t.ns; ns != "" && t.res.namespaced {
		_, _ = s.finishNamespace(ns)
	}
}

// podsFirst deletes namespace ns's pods before anything else in it, as
// Kubernetes' ordered namespace deletion does: those with finalizers are
// marked deleting and stay; how many stay.
func (s *Server) podsFirst(ns string) (int, error) {
	pods := s.byGV[corev1.SchemeGroupVersion]["pods"]
	if pods == nil {
		return 0, nil
	}
	t := target{res: pods, ns: ns}
	page, err := s.st.List(pods.prefix(ns), store.ListOptions{})
	if err != nil {
		return 0, apierrors.NewInternalError(err)
	}
	stay := 0
	for _, kv := range page.Items {
		cur, err := pods.decodeStored(kv)
		if err != nil {
			return 0, apierrors.NewInternalError(err)
		}
		held, err := s.holdForFinalizers(t, kv.Key, cur, kv)
		switch {
		case errors.Is(err, store.ErrConflict):
			stay++ // changed meanwhile: the next pass sees it
		case err != nil:
			return 0, err
		case held != nil:
			stay++
		default:
			if _, err := s.st.Delete(kv.Key, 0); err != nil && !errors.Is(err, store.ErrNotFound) {
				return 0, apierrors.NewInternalError(err)
			}
		}
	}
	return stay, nil
}

// contentRemains records on a terminating namespace that pods remain, in
// the conditions Kubernetes' namespace controller sets.
func (s *Server) contentRemains(name string, pods int) error {
	key := s.namespaces.key("", name)
	kv, err := s.st.Get(key)
	if err != nil {
		return err
	}
	obj, err := s.namespaces.decodeStored(kv)
	if err != nil {
		return err
	}
	ns := obj.(*corev1.Namespace)
	now := metav1.NewTime(s.now().Truncate(1e9))
	msg := fmt.Sprintf("Failed to delete all resource types, 1 remaining: unexpected items still remain in namespace: %s for gvr: /v1, Resource=pods", name)
	conds := []corev1.NamespaceCondition{
		{Type: corev1.NamespaceDeletionContentFailure, Status: corev1.ConditionTrue, LastTransitionTime: now, Reason: "ContentDeletionFailed", Message: msg},
		{Type: corev1.NamespaceContentRemaining, Status: corev1.ConditionTrue, LastTransitionTime: now, Reason: "SomeResourcesRemain",
			Message: fmt.Sprintf("Some resources are remaining: pods. has %d resource instances", pods)},
	}
	for _, c := range conds {
		ns.Status.Conditions = setNamespaceCondition(ns.Status.Conditions, c)
	}
	data, err := encodeStored(ns)
	if err != nil {
		return err
	}
	_, err = s.st.Update(key, data, kv.ModRevision)
	return err
}

func setNamespaceCondition(conds []corev1.NamespaceCondition, c corev1.NamespaceCondition) []corev1.NamespaceCondition {
	out := make([]corev1.NamespaceCondition, 0, len(conds)+1)
	for _, old := range conds {
		if old.Type == c.Type {
			if old.Status == c.Status {
				c.LastTransitionTime = old.LastTransitionTime
			}
			continue
		}
		out = append(out, old)
	}
	return append(out, c)
}

// heldBy is whether finalizers hold an object: the garbage collector's
// own (orphan, foregroundDeletion) don't, as the server orphans and
// deletes dependents itself.
func heldBy(finalizers []string) bool {
	for _, f := range finalizers {
		if f != metav1.FinalizerOrphanDependents && f != metav1.FinalizerDeleteDependents {
			return true
		}
	}
	return false
}
