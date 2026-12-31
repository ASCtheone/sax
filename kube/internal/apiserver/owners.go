package apiserver

import (
	"errors"
	"slices"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/store"
)

// leases are coordination.k8s.io/v1 Leases: what controllers elect a
// leader with.
func leases() *resource {
	return &resource{
		gvk:    coordinationv1.SchemeGroupVersion.WithKind("Lease"),
		plural: "leases", singular: "lease", namespaced: true,
		newObj:    func() runtime.Object { return &coordinationv1.Lease{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   func(runtime.Object, runtime.Object) {},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			l := obj.(*coordinationv1.Lease)
			if d := l.Spec.LeaseDurationSeconds; d != nil && *d <= 0 {
				return field.ErrorList{field.Invalid(field.NewPath("spec", "leaseDurationSeconds"), *d, "must be greater than 0")}
			}
			return nil
		},
		columns: []metav1.TableColumnDefinition{{Name: "Holder", Type: "string", Description: "Who holds the lease."}},
		cells: func(obj runtime.Object) []any {
			if h := obj.(*coordinationv1.Lease).Spec.HolderIdentity; h != nil {
				return []any{*h}
			}
			return []any{""}
		},
	}
}

// orphanDependents removes the owner references to uid, an object in
// namespace ns ("": cluster-scoped, so any namespace), from every object
// that has one: deletion with propagationPolicy Orphan, which the garbage
// collector then leaves alone.
func (s *Server) orphanDependents(ns string, uid types.UID) error {
	for _, res := range s.stored() {
		if !res.namespaced && ns != "" {
			continue
		}
		if err := s.orphanIn(res, ns, uid); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) orphanIn(res *resource, ns string, uid types.UID) error {
	after := ""
	for {
		page, err := s.st.List(res.prefix(ns), store.ListOptions{Limit: 500, After: after})
		if err != nil {
			return apierrors.NewInternalError(err)
		}
		for _, kv := range page.Items {
			if err := s.dropOwner(res, kv, uid); err != nil {
				return err
			}
			after = kv.Key
		}
		if !page.More {
			return nil
		}
	}
}

// dropOwner removes the owner reference to uid from the object at kv,
// retrying on conflicts.
func (s *Server) dropOwner(res *resource, kv store.KeyValue, uid types.UID) error {
	for range maxRetries {
		obj, err := res.decodeStored(kv)
		if err != nil {
			return apierrors.NewInternalError(err)
		}
		m, _ := meta.Accessor(obj)
		refs := m.GetOwnerReferences()
		kept := slices.DeleteFunc(slices.Clone(refs), func(r metav1.OwnerReference) bool { return r.UID == uid })
		if len(kept) == len(refs) {
			return nil
		}
		if len(kept) == 0 {
			kept = nil // none: no empty list on an unstructured object
		}
		m.SetOwnerReferences(kept)
		data, err := res.encode(obj)
		if err != nil {
			return apierrors.NewInternalError(err)
		}
		_, err = s.st.Update(kv.Key, data, kv.ModRevision)
		switch {
		case err == nil, errors.Is(err, store.ErrNotFound):
			return nil
		case !errors.Is(err, store.ErrConflict):
			return apierrors.NewInternalError(err)
		}
		if kv, err = s.st.Get(kv.Key); errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return apierrors.NewInternalError(err)
		}
	}
	return apierrors.NewConflict(res.groupResource(), "", errors.New("the dependent kept changing"))
}
