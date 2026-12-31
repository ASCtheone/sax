package apiserver

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Operation is what a write does, as admission sees it.
type Operation string

const (
	OpCreate Operation = "CREATE"
	OpUpdate Operation = "UPDATE"
	OpDelete Operation = "DELETE"
	// OpConnect is an exec, attach or port-forward (validated only)
	OpConnect Operation = "CONNECT"
)

// AdmissionRequest is a write, for admission: Object is the object as it
// will be stored (nil for a delete), OldObject the stored one (nil for a
// create).
type AdmissionRequest struct {
	Operation   Operation
	Kind        schema.GroupVersionKind
	Resource    schema.GroupVersionResource
	Subresource string
	Namespace   string
	Name        string
	User        User
	DryRun      bool
	Object      runtime.Object
	OldObject   runtime.Object
	// Options are the write's options: a CreateOptions, UpdateOptions or
	// DeleteOptions (for webhooks' AdmissionReview).
	Options runtime.Object
}

// Admitter is admission: Mutate runs once the server has defaulted an
// object, and may return a changed copy of it (never changing
// req.Object itself; nil keeps it); Validate runs once the object is
// valid, to refuse it. Both refuse with an error.
type Admitter interface {
	Mutate(ctx context.Context, req AdmissionRequest) (runtime.Object, error)
	Validate(ctx context.Context, req AdmissionRequest) error
}

// AddAdmitter makes every write go through a too (before the server
// serves), after the admitters added before it.
func (s *Server) AddAdmitter(a Admitter) {
	s.admitters = append(append([]Admitter(nil), s.admitters...), a)
}

func (s *Server) admissionRequest(o writeOptions, t target, op Operation, obj, old runtime.Object) AdmissionRequest {
	req := AdmissionRequest{
		Operation: op, Kind: t.res.gvk, Resource: t.res.gvk.GroupVersion().WithResource(t.res.plural),
		Subresource: t.sub, Namespace: t.ns, Name: t.name, User: o.user, DryRun: o.dryRun,
		Object: obj, OldObject: old, Options: admissionOptions(op, o),
	}
	if obj != nil {
		if m, err := meta.Accessor(obj); err == nil {
			req.Namespace, req.Name = m.GetNamespace(), m.GetName()
		}
	}
	return req
}

// mutate runs the mutating admitters on obj; they may not move it to
// another name or namespace. An object they changed is defaulted again,
// as Kubernetes does after mutating webhooks.
func (s *Server) mutate(o writeOptions, t target, op Operation, obj, old runtime.Object) (runtime.Object, error) {
	in := obj
	for _, a := range s.admitters {
		req := s.admissionRequest(o, t, op, obj, old)
		out, err := a.Mutate(o.context(), req)
		if err != nil {
			return nil, admissionErr(t, req.Name, err)
		}
		if out == nil {
			continue
		}
		m, err := meta.Accessor(out)
		if err != nil {
			return nil, apierrors.NewInternalError(fmt.Errorf("admission returned no object: %w", err))
		}
		if m.GetName() != req.Name || m.GetNamespace() != req.Namespace {
			return nil, apierrors.NewBadRequest("admission may not change an object's name or namespace")
		}
		obj = out
	}
	if obj != in && !t.res.finalSubs[t.sub] {
		t.res.prepare(obj, old)
	}
	return obj, nil
}

// admitValidate runs the validating admitters.
func (s *Server) admitValidate(o writeOptions, t target, op Operation, obj, old runtime.Object) error {
	for _, a := range s.admitters {
		req := s.admissionRequest(o, t, op, obj, old)
		if err := a.Validate(o.context(), req); err != nil {
			return admissionErr(t, req.Name, err)
		}
	}
	return nil
}

// admissionErr is a refusal as an API status: an admitter's own, or
// Forbidden.
func admissionErr(t target, name string, err error) error {
	if _, ok := err.(apierrors.APIStatus); ok {
		return err
	}
	return apierrors.NewForbidden(t.res.groupResource(), name, fmt.Errorf("admission: %w", err))
}
