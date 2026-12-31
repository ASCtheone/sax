package apiserver

import (
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
)

// The server's own reads and writes of objects (the bootstrap policy,
// token checks), straight to the store: no admission, and API errors as
// a client would get.

// getStored is res's object ns/name.
func (s *Server) getStored(res *resource, ns, name string) (runtime.Object, error) {
	t := target{res: res, ns: ns, name: name}
	kv, err := s.st.Get(res.key(ns, name))
	if err != nil {
		return nil, storeErr(t, name, err)
	}
	return res.decodeStored(kv)
}

// createStored stores obj, new, with a uid and creation time.
func (s *Server) createStored(res *resource, obj runtime.Object) (runtime.Object, error) {
	obj = obj.DeepCopyObject()
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	m.SetUID(uuid.NewUUID())
	m.SetCreationTimestamp(metav1.NewTime(s.now().Truncate(1e9)))
	m.SetResourceVersion("")
	obj.GetObjectKind().SetGroupVersionKind(res.gvk)
	data, err := encodeStored(obj)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	kv, err := s.st.Create(res.key(m.GetNamespace(), m.GetName()), data)
	if err != nil {
		return nil, storeErr(target{res: res}, m.GetName(), err)
	}
	return res.decodeStored(kv)
}

// updateStored stores obj over the revision its resourceVersion names.
func (s *Server) updateStored(res *resource, obj runtime.Object) (runtime.Object, error) {
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	rev, err := strconv.ParseInt(m.GetResourceVersion(), 10, 64)
	if err != nil {
		return nil, apierrors.NewBadRequest("an update needs the object's resourceVersion")
	}
	obj = obj.DeepCopyObject()
	obj.GetObjectKind().SetGroupVersionKind(res.gvk)
	data, err := encodeStored(obj)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	kv, err := s.st.Update(res.key(m.GetNamespace(), m.GetName()), data, rev)
	if err != nil {
		return nil, storeErr(target{res: res}, m.GetName(), err)
	}
	return res.decodeStored(kv)
}

// deleteStored deletes res's object ns/name.
func (s *Server) deleteStored(res *resource, ns, name string) error {
	if _, err := s.st.Delete(res.key(ns, name), 0); err != nil {
		return storeErr(target{res: res}, name, err)
	}
	return nil
}
