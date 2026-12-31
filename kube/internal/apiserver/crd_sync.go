package apiserver

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/asc/sax/kube/internal/store"
)

// crdWriteWait bounds how long a CRD write waits for this server to serve
// what it wrote.
const crdWriteWait = 5 * time.Second

// SyncCRDs serves the kinds of the CRDs in the store, following their
// changes until ctx ends. Every server runs it: with several on Raft,
// each learns of a CRD another one took from the store, not from the
// request that made it.
func (s *Server) SyncCRDs(ctx context.Context, logf func(string, ...any)) {
	s.custom.setSyncing(true)
	defer s.custom.setSyncing(false)
	for ctx.Err() == nil {
		err := s.syncCRDs(ctx, logf)
		if ctx.Err() != nil {
			return
		}
		logf("custom resource definitions: %v; listing them again", err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// syncCRDs lists the CRDs, then follows them until the watch fails.
func (s *Server) syncCRDs(ctx context.Context, logf func(string, ...any)) error {
	res := s.crdResource()
	byName := map[string][]*resource{}
	page, err := s.st.List(crdPrefix, store.ListOptions{})
	if err != nil {
		return err
	}
	for _, kv := range page.Items {
		name, rs := s.crdFromKV(res, kv, logf)
		byName[name] = rs
	}
	s.custom.replace(byName, page.Revision)
	s.syncAPIServicesLogged(logf)
	events, err := s.st.Watch(ctx, crdPrefix, page.Revision)
	if err != nil {
		return err
	}
	for ev := range events {
		if ev.Err != nil {
			return ev.Err
		}
		name, rs := s.crdFromKV(res, ev.KV, logf)
		if ev.Type == store.Deleted {
			rs = nil
		}
		s.custom.set(name, rs, ev.KV.ModRevision)
		s.custom.applied(ev.KV.ModRevision)
		s.syncAPIServicesLogged(logf)
	}
	return errors.New("the watch ended")
}

// crdFromKV is a stored CRD's name and served resources; a CRD that
// can't be served is logged, and serves nothing.
func (s *Server) crdFromKV(res *resource, kv store.KeyValue, logf func(string, ...any)) (string, []*resource) {
	name := strings.TrimPrefix(kv.Key, crdPrefix)
	obj, err := res.decodeStored(kv)
	if err != nil {
		logf("custom resource definition %s: %v", name, err)
		return name, nil
	}
	crd := obj.(*apiextensionsv1.CustomResourceDefinition)
	rs, err := crdResources(crd)
	if err != nil {
		logf("custom resource definition %s: %v", name, err)
	}
	s.wireConversion(crd, rs)
	return name, rs
}

// customFromStore looks a kind up from its CRD in the store, for a
// request that comes before SyncCRDs has seen the CRD.
func (s *Server) customFromStore(gv schema.GroupVersion, plural string) *resource {
	if !strings.Contains(gv.Group, ".") {
		return nil // CRDs' groups have a dot
	}
	kv, err := s.st.Get(crdPrefix + plural + "." + gv.Group)
	if err != nil {
		return nil
	}
	name, rs := s.crdFromKV(s.crdResource(), kv, func(string, ...any) {})
	s.custom.set(name, rs, kv.ModRevision)
	return s.custom.lookup(gv, plural)
}

// crdWritten waits until this server serves a CRD it wrote at rev.
func (s *Server) crdWritten(rev int64) { s.custom.waitFor(rev, crdWriteWait) }

// emptyCRD starts a CRD's deletion: it marks it terminating, so its kind
// takes no new objects, and deletes its objects (the work of its cleanup
// finalizer). It returns the preconditions left for deleting the CRD
// itself, which marking it changed.
func (s *Server) emptyCRD(t target, pre *metav1.Preconditions, o writeOptions) (*metav1.Preconditions, error) {
	key := t.res.key("", t.name)
	kv, err := s.st.Get(key)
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
	if o.dryRun {
		return pre, nil
	}
	crd := cur.(*apiextensionsv1.CustomResourceDefinition)
	setCRDCondition(crd, apiextensionsv1.Terminating, apiextensionsv1.ConditionTrue, "InstanceDeletionInProgress",
		"CustomResource deletion is in progress", metav1.NewTime(s.now().Truncate(time.Second)))
	marked, err := s.markDeleting(t, key, crd, kv.ModRevision)
	if err != nil {
		return nil, storeErr(t, t.name, err)
	}
	s.crdWritten(marked.ModRevision)
	if err := s.deleteCustomObjects(crd); err != nil {
		return nil, err
	}
	uid := crd.UID
	return &metav1.Preconditions{UID: &uid}, nil
}

// deleteCustomObjects deletes every object of a CRD's kind.
func (s *Server) deleteCustomObjects(crd *apiextensionsv1.CustomResourceDefinition) error {
	plural := crd.Status.AcceptedNames.Plural
	if plural == "" {
		return nil // never served
	}
	prefix := (&resource{gvk: schema.GroupVersionKind{Group: crd.Spec.Group}, plural: plural}).prefix("")
	for {
		page, err := s.st.List(prefix, store.ListOptions{Limit: 500})
		if err != nil {
			return apierrors.NewInternalError(err)
		}
		for _, kv := range page.Items {
			if _, err := s.st.Delete(kv.Key, 0); err != nil && !errors.Is(err, store.ErrNotFound) {
				return apierrors.NewInternalError(fmt.Errorf("delete %s: %w", kv.Key, err))
			}
		}
		if !page.More {
			return nil
		}
	}
}

// crdDeleted finishes a CRD's deletion: objects made while it was being
// deleted (on another server, before it saw the CRD terminating) go too.
func (s *Server) crdDeleted(obj runtime.Object) error {
	crd, ok := obj.(*apiextensionsv1.CustomResourceDefinition)
	if !ok {
		return nil
	}
	// its resourceVersion is the deletion's revision
	if rev, err := strconv.ParseInt(crd.ResourceVersion, 10, 64); err == nil {
		s.crdWritten(rev)
	}
	return s.deleteCustomObjects(crd)
}
