package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/store"
)

// maxRetries bounds an update's retries after a concurrent write.
const maxRetries = 5

// writeOptions are a write's query parameters.
type writeOptions struct {
	fv     fieldValidation
	dryRun bool
	// orphan: a delete removes dependents' references to the object
	orphan bool
	// ctx and user are the request's, for admission
	ctx  context.Context
	user User
	// manager is who managedFields record the write under; managerSub
	// the subresource they record, if not the request's (scale)
	manager, managerSub string
	// applied: a server-side apply already set the managedFields
	applied bool
}

// context is the request's context, or Background for a write the server
// makes itself.
func (o writeOptions) context() context.Context {
	if o.ctx == nil {
		return context.Background()
	}
	return o.ctx
}

func parseWriteOptions(r *http.Request) (writeOptions, error) {
	q := r.URL.Query()
	fv, err := parseFieldValidation(q.Get("fieldValidation"))
	if err != nil {
		return writeOptions{}, err
	}
	o := writeOptions{fv: fv, ctx: r.Context(), manager: q.Get("fieldManager")}
	if errs := metav1validation.ValidateFieldManager(o.manager, field.NewPath("fieldManager")); len(errs) > 0 {
		return writeOptions{}, apierrors.NewInvalid(optionsGK(r.Method), "", errs)
	}
	if o.manager == "" {
		o.manager = managerFromAgent(r)
	}
	o.user, _ = UserFrom(r.Context())
	for _, d := range q["dryRun"] {
		if d != metav1.DryRunAll {
			return writeOptions{}, apierrors.NewBadRequest(fmt.Sprintf("dryRun must be All, not %q", d))
		}
		o.dryRun = true
	}
	return o, nil
}

func readBody(r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, apierrors.NewBadRequest("read the body: " + err.Error())
	}
	if len(b) > maxBody {
		return nil, apierrors.NewRequestEntityTooLargeError(fmt.Sprintf("the body is over %d bytes", maxBody))
	}
	return b, nil
}

// internalErr is err as an API error: its own status, or an internal
// error.
func internalErr(err error) error {
	if _, ok := err.(apierrors.APIStatus); ok {
		return err
	}
	return apierrors.NewInternalError(err)
}

// storeErr is a store error as an API error about t's object.
func storeErr(t target, name string, err error) error {
	gr := t.res.groupResource()
	switch {
	case errors.Is(err, store.ErrNotFound):
		return apierrors.NewNotFound(gr, name)
	case errors.Is(err, store.ErrExists):
		return apierrors.NewAlreadyExists(gr, name)
	case errors.Is(err, store.ErrConflict):
		return apierrors.NewConflict(gr, name, errors.New("the object has been modified; please apply your changes to the latest version and try again"))
	case errors.Is(err, store.ErrCompacted):
		return apierrors.NewResourceExpired("too old resource version: " + err.Error())
	case errors.Is(err, store.ErrFutureRevision):
		return apierrors.NewTimeoutError("Too large resource version: "+err.Error(), 1)
	}
	return apierrors.NewInternalError(err)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request, t target) {
	obj, warns, err := s.doCreate(r, t)
	if err != nil {
		writeStatus(w, err)
		return
	}
	warn(w, warns)
	s.writeObject(w, r, t.res, http.StatusCreated, obj)
}

func (s *Server) doCreate(r *http.Request, t target) (runtime.Object, []string, error) {
	o, err := parseWriteOptions(r)
	if err != nil {
		return nil, nil, err
	}
	body, err := bodyJSON(r)
	if err != nil {
		return nil, nil, err
	}
	obj, warns, err := t.res.decodeObject(body, o.fv)
	if err != nil {
		return nil, nil, err
	}
	obj, err = s.createObject(t, o, obj)
	return obj, warns, err
}

// createObject stores obj, a new object of t's kind, after admission.
func (s *Server) createObject(t target, o writeOptions, obj runtime.Object) (runtime.Object, error) {
	var err error
	if c := t.res.custom; c != nil && c.terminating {
		return nil, apierrors.NewMethodNotSupported(t.res.groupResource(), "create")
	}
	m, _ := meta.Accessor(obj)
	if err := placeIn(t, m); err != nil {
		return nil, err
	}
	if m.GetName() == "" && m.GetGenerateName() != "" {
		m.SetName(m.GetGenerateName() + utilrand.String(5))
	}
	m.SetUID(uuid.NewUUID())
	m.SetCreationTimestamp(metav1.NewTime(s.now().Truncate(1e9)))
	m.SetResourceVersion("")
	m.SetDeletionTimestamp(nil)
	m.SetDeletionGracePeriodSeconds(nil)
	m.SetGeneration(0)
	if t.res.hasSpec {
		m.SetGeneration(1)
	}
	if t.res.status && !t.res.statusOnCreate {
		if obj, err = clearStatus(t.res, obj); err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		m, _ = meta.Accessor(obj)
	}
	if !o.applied {
		obj = trackUpdate(t, o, emptyObject(t.res), obj)
		m, _ = meta.Accessor(obj)
	}
	t.res.prepare(obj, nil)
	if t.res.creator != nil {
		t.res.creator(o.user, obj)
	}
	if t.res.admit != nil {
		if err := t.res.admit(s, obj, nil); err != nil {
			return nil, err
		}
	}
	if obj, err = s.mutate(o, t, OpCreate, obj, nil); err != nil {
		return nil, err
	}
	m, _ = meta.Accessor(obj)
	if err := validate(t.res, obj, nil); err != nil {
		return nil, err
	}
	if err := s.admitValidate(o, t, OpCreate, obj, nil); err != nil {
		return nil, err
	}
	if t.res.namespaced {
		if err := s.namespaceOpen(t, m.GetNamespace()); err != nil {
			return nil, err
		}
	}
	data, err := t.res.encode(obj)
	if err != nil {
		return nil, internalErr(err)
	}
	if o.dryRun {
		return obj, nil
	}
	kv, err := s.st.Create(t.res.key(m.GetNamespace(), m.GetName()), data)
	if err != nil {
		return nil, storeErr(t, m.GetName(), err)
	}
	if t.res == s.crdResource() {
		s.crdWritten(kv.ModRevision)
	}
	return t.res.decodeStored(kv)
}

// placeIn checks an object's namespace (and, for a named target, its
// name) against the request's path, filling in what the body left out.
func placeIn(t target, m metav1.Object) error {
	if !t.res.namespaced {
		m.SetNamespace("")
	} else if m.GetNamespace() == "" {
		m.SetNamespace(t.ns)
	} else if m.GetNamespace() != t.ns {
		return apierrors.NewBadRequest("the namespace of the provided object does not match the namespace sent on the request")
	}
	if t.name == "" {
		return nil
	}
	if m.GetName() == "" {
		m.SetName(t.name)
	} else if m.GetName() != t.name {
		return apierrors.NewBadRequest(fmt.Sprintf("the name of the object (%s) does not match the name on the URL (%s)", m.GetName(), t.name))
	}
	return nil
}

// validate checks obj's metadata and content; old is nil on create.
func validate(res *resource, obj, old runtime.Object) error {
	m, _ := meta.Accessor(obj)
	path := field.NewPath("metadata")
	errs := apivalidation.ValidateObjectMetaAccessor(m, res.namespaced, res.validName, path)
	if old != nil {
		om, _ := meta.Accessor(old)
		errs = append(errs, apivalidation.ValidateObjectMetaAccessorUpdate(m, om, path)...)
	}
	errs = append(errs, res.validate(obj, old)...)
	if len(errs) > 0 {
		return apierrors.NewInvalid(res.gvk.GroupKind(), m.GetName(), errs)
	}
	return nil
}

// validateWrite checks an update of t's object: by its subresource's own
// rules, if it has them.
func validateWrite(t target, obj, old runtime.Object) error {
	if v := t.res.subValidate[t.sub]; v != nil {
		res := *t.res
		res.validate = v
		return validate(&res, obj, old)
	}
	return validate(t.res, obj, old)
}

// namespaceOpen checks that namespace ns exists and takes new objects.
func (s *Server) namespaceOpen(t target, ns string) error {
	nsRes := s.namespaces
	kv, err := s.st.Get(nsRes.key("", ns))
	if errors.Is(err, store.ErrNotFound) {
		return apierrors.NewNotFound(nsRes.groupResource(), ns)
	}
	if err != nil {
		return apierrors.NewInternalError(err)
	}
	obj, err := nsRes.decodeStored(kv)
	if err != nil {
		return apierrors.NewInternalError(err)
	}
	if m, _ := meta.Accessor(obj); m.GetDeletionTimestamp() != nil {
		return apierrors.NewForbidden(t.res.groupResource(), "", fmt.Errorf("unable to create new content in namespace %s because it is being terminated", ns))
	}
	return nil
}

// replace is PUT.
func (s *Server) replace(w http.ResponseWriter, r *http.Request, t target) {
	o, err := parseWriteOptions(r)
	if err == nil {
		var body []byte
		if body, err = bodyJSON(r); err == nil {
			var obj runtime.Object
			var warns []string
			if obj, warns, err = t.res.decodeObject(body, o.fv); err == nil {
				m, _ := meta.Accessor(obj)
				if err = placeIn(t, m); err == nil {
					obj, err = s.update(t, o, func(runtime.Object) (runtime.Object, error) { return obj.DeepCopyObject(), nil })
					if err == nil {
						warn(w, warns)
						s.writeObject(w, r, t.res, http.StatusOK, obj)
						return
					}
				}
			}
		}
	}
	writeStatus(w, err)
}

// update reads t's object, makes the new one with mutate (whose
// resourceVersion, if set, must be the current one), and writes it,
// trying again when another write got in between.
func (s *Server) update(t target, o writeOptions, mutate func(cur runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
	key := t.res.key(t.ns, t.name)
	for range maxRetries {
		kv, err := s.st.Get(key)
		if err != nil {
			return nil, storeErr(t, t.name, err)
		}
		cur, err := t.res.decodeStored(kv)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		obj, err := mutate(cur.DeepCopyObject())
		if err != nil {
			return nil, err
		}
		m, _ := meta.Accessor(obj)
		cm, _ := meta.Accessor(cur)
		if rv := m.GetResourceVersion(); rv != "" {
			n, err := strconv.ParseInt(rv, 10, 64)
			if err != nil {
				return nil, apierrors.NewBadRequest(fmt.Sprintf("invalid resourceVersion %q", rv))
			}
			if n != kv.ModRevision {
				return nil, storeErr(t, t.name, store.ErrConflict)
			}
		}
		if err := placeIn(t, m); err != nil {
			return nil, err
		}
		m.SetUID(cm.GetUID())
		m.SetCreationTimestamp(cm.GetCreationTimestamp())
		m.SetDeletionTimestamp(cm.GetDeletionTimestamp())
		m.SetDeletionGracePeriodSeconds(cm.GetDeletionGracePeriodSeconds())
		m.SetGeneration(cm.GetGeneration())
		m.SetResourceVersion(cm.GetResourceVersion())
		applied := obj
		if obj, err = keepServerFields(t, obj, cur); err != nil {
			if _, ok := err.(apierrors.APIStatus); ok { // a subresource's refusal
				return nil, err
			}
			return nil, apierrors.NewInternalError(err)
		}
		if o.applied {
			keepApplied(o, obj, applied)
		} else {
			obj = trackUpdate(t, o, cur, obj)
		}
		if !t.res.finalSubs[t.sub] {
			t.res.prepare(obj, cur)
		}
		if t.res.admit != nil {
			if err := t.res.admit(s, obj, cur); err != nil {
				return nil, err
			}
		}
		if obj, err = s.mutate(o, t, OpUpdate, obj, cur); err != nil {
			return nil, err
		}
		if err := validateWrite(t, obj, cur); err != nil {
			return nil, err
		}
		if err := s.admitValidate(o, t, OpUpdate, obj, cur); err != nil {
			return nil, err
		}
		data, err := t.res.encode(obj)
		if err != nil {
			return nil, internalErr(err)
		}
		if old, _ := t.res.encode(cur); bytes.Equal(data, old) || o.dryRun {
			return obj, nil // nothing changed: no new revision
		}
		kv, err = s.st.Update(key, data, kv.ModRevision)
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return nil, storeErr(t, t.name, err)
		}
		if t.res == s.crdResource() {
			s.crdWritten(kv.ModRevision)
		}
		out, err := t.res.decodeStored(kv)
		if err == nil && finalized(cur, out) {
			s.removeFinalized(t, kv)
		}
		return out, err
	}
	return nil, storeErr(t, t.name, store.ErrConflict)
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request, t target) {
	o, err := parseWriteOptions(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	pre, policy, grace, err := deleteOptions(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	obj, whole, err := s.deleteObject(t, pre, policy, grace, o)
	if err != nil {
		writeStatus(w, err)
		return
	}
	if whole {
		s.writeObject(w, r, t.res, http.StatusOK, obj)
		return
	}
	m, _ := meta.Accessor(obj)
	writeJSON(w, http.StatusOK, &metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess,
		Details: &metav1.StatusDetails{Name: t.name, Group: t.res.gvk.Group, Kind: t.res.plural, UID: m.GetUID()}})
}

// deleteObject deletes t's object and returns it; whole: the answer is
// the object itself (a pod its node still stops, a terminating
// namespace), not a Status.
func (s *Server) deleteObject(t target, pre *metav1.Preconditions, policy metav1.DeletionPropagation, grace *int64, o writeOptions) (runtime.Object, bool, error) {
	if t.res.plural == "pods" && t.res.gvk.Group == "" {
		obj, going, err := s.terminatePod(t, pre, grace, o)
		if err != nil || going { // its node stops it, then deletes it
			return obj, true, err
		}
	}
	if t.res.plural == "namespaces" && t.res.gvk.Group == "" {
		obj, err := s.deleteNamespace(t, pre, o)
		return obj, true, err
	}
	isCRD := t.res == s.crdResource()
	if isCRD {
		var err error
		if pre, err = s.emptyCRD(t, pre, o); err != nil {
			return nil, false, err
		}
	}
	o.orphan = policy == metav1.DeletePropagationOrphan
	obj, err := s.remove(t, t.ns, t.name, pre, o)
	if err == nil && isCRD && !o.dryRun {
		err = s.crdDeleted(obj)
	}
	return obj, false, err
}

// propagationPolicies are what a delete may ask for. Foreground is
// Background so far: the owner goes at once, its dependents after.
var propagationPolicies = []metav1.DeletionPropagation{metav1.DeletePropagationBackground, metav1.DeletePropagationForeground, metav1.DeletePropagationOrphan}

// deleteOptions reads DeleteOptions' preconditions, propagation policy
// and grace period from the body, and the policy and grace period from the
// query.
func deleteOptions(r *http.Request) (*metav1.Preconditions, metav1.DeletionPropagation, *int64, error) {
	q := r.URL.Query()
	policy := metav1.DeletionPropagation(q.Get("propagationPolicy"))
	body, err := bodyJSON(r)
	if err != nil {
		return nil, "", nil, err
	}
	var opts metav1.DeleteOptions
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &opts); err != nil {
			return nil, "", nil, apierrors.NewBadRequest("decode the DeleteOptions: " + err.Error())
		}
	}
	if g := q.Get("gracePeriodSeconds"); g != "" && opts.GracePeriodSeconds == nil {
		n, err := strconv.ParseInt(g, 10, 64)
		if err != nil {
			return nil, "", nil, apierrors.NewBadRequest(fmt.Sprintf("invalid gracePeriodSeconds %q", g))
		}
		opts.GracePeriodSeconds = &n
	}
	if opts.PropagationPolicy != nil {
		policy = *opts.PropagationPolicy
	}
	if opts.OrphanDependents != nil && *opts.OrphanDependents { // the deprecated form
		policy = metav1.DeletePropagationOrphan
	}
	if policy != "" && !slices.Contains(propagationPolicies, policy) {
		return nil, "", nil, apierrors.NewBadRequest(fmt.Sprintf("propagationPolicy %q is not one of %v", policy, propagationPolicies))
	}
	return opts.Preconditions, policy, opts.GracePeriodSeconds, nil
}

// remove deletes an object, checking the preconditions, and returns it as
// it was.
func (s *Server) remove(t target, ns, name string, pre *metav1.Preconditions, o writeOptions) (runtime.Object, error) {
	key := t.res.key(ns, name)
	for range maxRetries {
		kv, err := s.st.Get(key)
		if err != nil {
			return nil, storeErr(t, name, err)
		}
		cur, err := t.res.decodeStored(kv)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		if err := checkPreconditions(t, cur, pre); err != nil {
			return nil, err
		}
		if t.res.admitDelete != nil {
			if err := t.res.admitDelete(cur); err != nil {
				return nil, err
			}
		}
		dt := t
		dt.ns, dt.name = ns, name
		if err := s.admitValidate(o, dt, OpDelete, nil, cur); err != nil {
			return nil, err
		}
		if o.dryRun {
			return cur, nil
		}
		if o.orphan {
			// mark it going first, so no controller adopts what it
			// orphans, then orphan, then delete
			if kv, err = s.markDeleting(t, key, cur, kv.ModRevision); errors.Is(err, store.ErrConflict) {
				continue
			} else if err != nil {
				return nil, err
			}
			m, _ := meta.Accessor(cur)
			if err := s.orphanDependents(ns, m.GetUID()); err != nil {
				return nil, err
			}
			o.orphan = false
		}
		held, err := s.holdForFinalizers(t, key, cur, kv)
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return nil, storeErr(t, name, err)
		}
		if held != nil {
			return held, nil
		}
		gone, err := s.st.Delete(key, kv.ModRevision)
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return nil, storeErr(t, name, err)
		}
		return t.res.decodeStored(gone)
	}
	return nil, storeErr(t, name, store.ErrConflict)
}

// markDeleting sets cur's deletionTimestamp, stored at revision rev.
func (s *Server) markDeleting(t target, key string, cur runtime.Object, rev int64) (store.KeyValue, error) {
	m, _ := meta.Accessor(cur)
	if m.GetDeletionTimestamp() != nil {
		return s.st.Get(key)
	}
	now := metav1.NewTime(s.now().Truncate(time.Second))
	m.SetDeletionTimestamp(&now)
	data, err := t.res.encode(cur)
	if err != nil {
		return store.KeyValue{}, apierrors.NewInternalError(err)
	}
	kv, err := s.st.Update(key, data, rev)
	if err != nil && !errors.Is(err, store.ErrConflict) {
		return kv, storeErr(t, m.GetName(), err)
	}
	return kv, err
}

func checkPreconditions(t target, obj runtime.Object, pre *metav1.Preconditions) error {
	if pre == nil {
		return nil
	}
	m, _ := meta.Accessor(obj)
	if pre.UID != nil && *pre.UID != m.GetUID() {
		return apierrors.NewConflict(t.res.groupResource(), m.GetName(), fmt.Errorf("precondition failed: UID in precondition: %v, UID in object meta: %v", *pre.UID, m.GetUID()))
	}
	if pre.ResourceVersion != nil && *pre.ResourceVersion != m.GetResourceVersion() {
		return apierrors.NewConflict(t.res.groupResource(), m.GetName(), fmt.Errorf("precondition failed: ResourceVersion in precondition: %v, ResourceVersion in object meta: %v", *pre.ResourceVersion, m.GetResourceVersion()))
	}
	return nil
}
