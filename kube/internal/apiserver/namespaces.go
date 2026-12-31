package apiserver

import (
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"

	"github.com/asc/sax/kube/internal/store"
)

// systemNamespaces exist in every cluster, and can't be deleted (but for
// kube-node-lease).
var systemNamespaces = []string{metav1.NamespaceDefault, metav1.NamespaceSystem, metav1.NamespacePublic, corev1.NamespaceNodeLease}

// Init creates the system namespaces that don't exist yet.
func (s *Server) Init() error {
	res := s.namespaces
	for _, name := range systemNamespaces {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, UID: uuid.NewUUID(),
			CreationTimestamp: metav1.NewTime(s.now().Truncate(1e9))}}
		ns.GetObjectKind().SetGroupVersionKind(res.gvk)
		res.prepare(ns, nil)
		data, err := encodeStored(ns)
		if err != nil {
			return err
		}
		if _, err := s.st.Create(res.key("", name), data); err != nil && !errors.Is(err, store.ErrExists) {
			return fmt.Errorf("create namespace %s: %w", name, err)
		}
	}
	return s.initRuntimeClasses()
}

// deleteNamespace marks namespace t.name as terminating, deletes what is
// in it, then deletes it, and returns it as it was while terminating.
// (A namespace controller, in milestone k0.3, takes this over.)
func (s *Server) deleteNamespace(t target, pre *metav1.Preconditions, o writeOptions) (runtime.Object, error) {
	switch t.name {
	case metav1.NamespaceDefault, metav1.NamespaceSystem, metav1.NamespacePublic:
		return nil, apierrors.NewForbidden(t.res.groupResource(), t.name, errors.New("this namespace may not be deleted"))
	}
	kv, err := s.st.Get(t.res.key("", t.name))
	if err != nil {
		return nil, storeErr(t, t.name, err)
	}
	cur, err := t.res.decodeStored(kv)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if err := checkPreconditions(t, cur, pre); err != nil {
		return nil, err
	}
	ns := cur.(*corev1.Namespace)
	if o.dryRun {
		return ns, nil
	}
	if ns.DeletionTimestamp == nil {
		now := metav1.NewTime(s.now().Truncate(1e9))
		ns.DeletionTimestamp = &now
		ns.Status.Phase = corev1.NamespaceTerminating
		data, err := encodeStored(ns)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		if kv, err = s.st.Update(t.res.key("", t.name), data, kv.ModRevision); err != nil {
			return nil, storeErr(t, t.name, err)
		}
		if cur, err = t.res.decodeStored(kv); err != nil {
			return nil, apierrors.NewInternalError(err)
		}
	}
	if _, err := s.finishNamespace(t.name); err != nil {
		return nil, err
	}
	return cur, nil
}

// finishNamespace empties terminating namespace name, pods first, and
// deletes it: done is false while pods with finalizers remain (a write
// that finalizes the last one calls it again).
func (s *Server) finishNamespace(name string) (done bool, err error) {
	kv, err := s.st.Get(s.namespaces.key("", name))
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, apierrors.NewInternalError(err)
	}
	obj, err := s.namespaces.decodeStored(kv)
	if err != nil {
		return false, apierrors.NewInternalError(err)
	}
	if obj.(*corev1.Namespace).DeletionTimestamp == nil {
		return false, nil
	}
	stay, err := s.podsFirst(name)
	if err != nil {
		return false, err
	}
	if stay > 0 {
		if err := s.contentRemains(name, stay); err != nil && !errors.Is(err, store.ErrConflict) {
			return false, apierrors.NewInternalError(err)
		}
		return false, nil
	}
	if err := s.emptyNamespace(name); err != nil {
		return false, err
	}
	if _, err := s.st.Delete(s.namespaces.key("", name), 0); err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, apierrors.NewInternalError(err)
	}
	return true, nil
}

// emptyNamespace deletes every object in namespace ns.
func (s *Server) emptyNamespace(ns string) error {
	for _, res := range s.stored() {
		if !res.namespaced {
			continue
		}
		for {
			page, err := s.st.List(res.prefix(ns), store.ListOptions{Limit: 500})
			if err != nil {
				return apierrors.NewInternalError(err)
			}
			for _, kv := range page.Items {
				if _, err := s.st.Delete(kv.Key, 0); err != nil && !errors.Is(err, store.ErrNotFound) {
					return apierrors.NewInternalError(err)
				}
			}
			if !page.More {
				break
			}
		}
	}
	return nil
}

// finalizeNamespace is a write to a namespace's finalize subresource: the
// live namespace with the request's spec.finalizers, as Kubernetes'.
func finalizeNamespace(cur, obj runtime.Object) (runtime.Object, error) {
	in, ok := obj.(*corev1.Namespace)
	if !ok {
		return nil, fmt.Errorf("finalize: %T is not a Namespace", obj)
	}
	out := cur.(*corev1.Namespace).DeepCopy()
	out.Spec.Finalizers = slices.Clone(in.Spec.Finalizers)
	return out, nil
}
