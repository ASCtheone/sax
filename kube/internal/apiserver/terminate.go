package apiserver

import (
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/asc/sax/kube/internal/store"
)

// terminatePod is a pod's graceful deletion: a pod running on a node is
// marked terminating (deletionTimestamp, deletionGracePeriodSeconds), and
// its node stops its containers within the grace period and then deletes
// it, with a grace period of 0. going is whether it was marked, rather
// than to be deleted now: a pod on no node, finished, or with a grace
// period of 0 goes at once.
func (s *Server) terminatePod(t target, pre *metav1.Preconditions, grace *int64, o writeOptions) (obj runtime.Object, going bool, err error) {
	key := t.res.key(t.ns, t.name)
	for range maxRetries {
		kv, err := s.st.Get(key)
		if err != nil {
			return nil, false, storeErr(t, t.name, err)
		}
		cur, err := t.res.decodeStored(kv)
		if err != nil {
			return nil, false, apierrors.NewInternalError(err)
		}
		if err := checkPreconditions(t, cur, pre); err != nil {
			return nil, false, err
		}
		p := cur.(*corev1.Pod)
		g := gracePeriod(p, grace)
		if g == 0 {
			return nil, false, nil // removed now, admitted there
		}
		// a graceful delete is a delete to admission too (NodeRestriction)
		if err := s.admitValidate(o, t, OpDelete, nil, cur); err != nil {
			return nil, false, err
		}
		if old := p.DeletionGracePeriodSeconds; p.DeletionTimestamp != nil && old != nil && *old <= g {
			return p, true, nil // going already, as soon or sooner
		}
		if o.dryRun {
			return p, true, nil
		}
		at := metav1.NewTime(s.now().Add(time.Duration(g) * time.Second).Truncate(time.Second))
		p.DeletionTimestamp, p.DeletionGracePeriodSeconds = &at, &g
		p.Generation++ // as kube-apiserver's: a graceful delete is a change to the pod's spec
		data, err := encodeStored(p)
		if err != nil {
			return nil, false, apierrors.NewInternalError(err)
		}
		kv, err = s.st.Update(key, data, kv.ModRevision)
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return nil, false, storeErr(t, t.name, err)
		}
		obj, err := t.res.decodeStored(kv)
		return obj, true, err
	}
	return nil, false, storeErr(t, t.name, store.ErrConflict)
}

// gracePeriod is how long p's node has to stop it: 0 (now) if it is on no
// node or finished, else what the delete asked for, else the pod's own.
func gracePeriod(p *corev1.Pod, asked *int64) int64 {
	switch {
	case p.Spec.NodeName == "", p.Status.Phase == corev1.PodSucceeded, p.Status.Phase == corev1.PodFailed:
		return 0
	case asked != nil:
		return max(0, *asked)
	case p.Spec.TerminationGracePeriodSeconds != nil:
		return max(0, *p.Spec.TerminationGracePeriodSeconds)
	}
	return corev1.DefaultTerminationGracePeriodSeconds
}
