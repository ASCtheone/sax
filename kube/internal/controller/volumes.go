package controller

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	storagelisters "k8s.io/client-go/listers/storage/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"

	"github.com/asc/sax/kube/internal/apiserver"
)

// Annotations of Kubernetes' volume binding and provisioning.
const (
	// SelectedNodeAnnotation is the node the scheduler chose for a claim
	// that waits for its first consumer.
	SelectedNodeAnnotation  = "volume.kubernetes.io/selected-node"
	provisionedByAnnotation = "pv.kubernetes.io/provisioned-by"
	provisionerAnnotation   = "volume.kubernetes.io/storage-provisioner"
	boundByController       = "pv.kubernetes.io/bound-by-controller"
	bindCompleted           = "pv.kubernetes.io/bind-completed"
)

// volumes binds PersistentVolumeClaims to PersistentVolumes, as
// kube-controller-manager's persistent volume controller does, and
// provisions local-path volumes: a directory on the node the claim's
// first pod was scheduled to.
type volumes struct {
	client  kubernetes.Interface
	claims  corelisters.PersistentVolumeClaimLister
	vols    corelisters.PersistentVolumeLister
	classes storagelisters.StorageClassLister
	logf    Logf
	*loop
}

func newVolumes(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*volumes, error) {
	c := &volumes{client: client, claims: f.Core().V1().PersistentVolumeClaims().Lister(), vols: f.Core().V1().PersistentVolumes().Lister(),
		classes: f.Storage().V1().StorageClasses().Lister(), logf: logf}
	c.loop = newLoop("persistentvolume-binder", logf, c.sync)
	claim := func(obj any) {
		if m := object(obj); m != nil {
			c.q.Add("claim/" + m.GetNamespace() + "/" + m.GetName())
		}
	}
	if _, err := f.Core().V1().PersistentVolumeClaims().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: claim, UpdateFunc: func(_, obj any) { claim(obj) },
		DeleteFunc: func(obj any) {
			claim(obj)
			c.allVolumes() // one of them may be its
		},
	}); err != nil {
		return nil, err
	}
	_, err := f.Core().V1().PersistentVolumes().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: c.volumeChanged, UpdateFunc: func(_, obj any) { c.volumeChanged(obj) }, DeleteFunc: c.volumeChanged,
	})
	return c, err
}

// volumeChanged queues the volume, its claim, and the pending claims a
// newly available volume may fit.
func (c *volumes) volumeChanged(obj any) {
	m := object(obj)
	if m == nil {
		return
	}
	c.q.Add("volume/" + m.GetName())
	if pv, ok := obj.(*corev1.PersistentVolume); ok && pv.Spec.ClaimRef != nil {
		c.q.Add("claim/" + pv.Spec.ClaimRef.Namespace + "/" + pv.Spec.ClaimRef.Name)
		return
	}
	claims, _ := c.claims.List(labels.Everything())
	for _, pvc := range claims {
		if pvc.Spec.VolumeName == "" {
			c.q.Add("claim/" + pvc.Namespace + "/" + pvc.Name)
		}
	}
}

func (c *volumes) allVolumes() {
	vols, _ := c.vols.List(labels.Everything())
	for _, pv := range vols {
		c.q.Add("volume/" + pv.Name)
	}
}

func (c *volumes) sync(ctx context.Context, k string) error {
	kind, rest, _ := strings.Cut(k, "/")
	if kind == "volume" {
		return c.syncVolume(ctx, rest)
	}
	ns, name, err := cache.SplitMetaNamespaceKey(rest)
	if err != nil {
		return nil
	}
	pvc, err := c.claims.PersistentVolumeClaims(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if pvc.DeletionTimestamp != nil {
		return nil
	}
	if pvc.Spec.VolumeName != "" {
		return c.syncBound(ctx, pvc)
	}
	return c.bindOrProvision(ctx, pvc)
}

// syncBound finishes a binding: the volume's claimRef and both statuses.
func (c *volumes) syncBound(ctx context.Context, pvc *corev1.PersistentVolumeClaim) error {
	pv, err := c.vols.Get(pvc.Spec.VolumeName)
	if apierrors.IsNotFound(err) {
		return c.claimStatus(ctx, pvc, corev1.ClaimLost, nil)
	} else if err != nil {
		return err
	}
	switch r := pv.Spec.ClaimRef; {
	case r == nil || r.UID == "" && r.Name == pvc.Name && r.Namespace == pvc.Namespace:
		if pv, err = c.claimVolume(ctx, pv, pvc); err != nil {
			return err
		}
	case r.UID != pvc.UID:
		return c.claimStatus(ctx, pvc, corev1.ClaimLost, nil) // another claim's
	}
	if err := c.volumePhase(ctx, pv, corev1.VolumeBound, ""); err != nil {
		return err
	}
	return c.claimStatus(ctx, pvc, corev1.ClaimBound, pv)
}

// bindOrProvision finds an available volume for the claim and binds it,
// or provisions one if its class is local-path and the scheduler chose
// its node.
func (c *volumes) bindOrProvision(ctx context.Context, pvc *corev1.PersistentVolumeClaim) error {
	class := ""
	if pvc.Spec.StorageClassName != nil {
		class = *pvc.Spec.StorageClassName
	}
	var sc *storagev1.StorageClass
	if class != "" {
		sc, _ = c.classes.Get(class)
	}
	node := pvc.Annotations[SelectedNodeAnnotation]
	if pv := c.match(pvc, class, node); pv != nil {
		bound, err := c.claimVolume(ctx, pv, pvc)
		if err != nil {
			return err
		}
		upd := pvc.DeepCopy()
		upd.Spec.VolumeName = bound.Name
		setAnnotation(&upd.ObjectMeta, bindCompleted, "yes")
		setAnnotation(&upd.ObjectMeta, boundByController, "yes")
		if _, err := c.client.CoreV1().PersistentVolumeClaims(pvc.Namespace).Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("bind claim %s/%s: %w", pvc.Namespace, pvc.Name, err)
		}
		c.logf("claim %s/%s: bound to %s", pvc.Namespace, pvc.Name, bound.Name)
		return nil
	}
	if sc == nil || sc.Provisioner != apiserver.LocalPathProvisioner || node == "" {
		return nil // waits: for a volume, its first pod, or another provisioner
	}
	return c.provision(ctx, pvc, sc, node)
}

// match is the smallest available volume the claim fits, preferring one
// bound to it by name.
func (c *volumes) match(pvc *corev1.PersistentVolumeClaim, class, node string) *corev1.PersistentVolume {
	vols, err := c.vols.List(labels.Everything())
	if err != nil {
		return nil
	}
	want := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	var sel labels.Selector
	if pvc.Spec.Selector != nil {
		if sel, err = metav1.LabelSelectorAsSelector(pvc.Spec.Selector); err != nil {
			return nil
		}
	}
	var best *corev1.PersistentVolume
	for _, pv := range vols {
		r := pv.Spec.ClaimRef
		preBound := r != nil && r.Namespace == pvc.Namespace && r.Name == pvc.Name && (r.UID == "" || r.UID == pvc.UID)
		switch {
		case pv.DeletionTimestamp != nil, r != nil && !preBound, pv.Status.Phase != corev1.VolumeAvailable && !preBound:
			continue
		case pv.Spec.StorageClassName != class, !modesCover(pv.Spec.AccessModes, pvc.Spec.AccessModes):
			continue
		case sel != nil && !sel.Matches(labels.Set(pv.Labels)):
			continue
		}
		have := pv.Spec.Capacity[corev1.ResourceStorage]
		if have.Cmp(want) < 0 || node != "" && !volumeOnNode(pv, node) {
			continue
		}
		if preBound {
			return pv
		}
		if best == nil {
			best = pv
		} else if bc := best.Spec.Capacity[corev1.ResourceStorage]; have.Cmp(bc) < 0 {
			best = pv
		}
	}
	return best
}

func modesCover(have, want []corev1.PersistentVolumeAccessMode) bool {
	for _, m := range want {
		if !slices.Contains(have, m) {
			return false
		}
	}
	return true
}

// volumeOnNode is whether the volume's node affinity allows node, by its
// hostname label (the name, as the agent registers it).
func volumeOnNode(pv *corev1.PersistentVolume, node string) bool {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return true
	}
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node, Labels: map[string]string{corev1.LabelHostname: node}}}
	ok, _ := nodeaffinity.NewLazyErrorNodeSelector(pv.Spec.NodeAffinity.Required).Match(n)
	return ok
}

// claimVolume points the volume's claimRef at the claim.
func (c *volumes) claimVolume(ctx context.Context, pv *corev1.PersistentVolume, pvc *corev1.PersistentVolumeClaim) (*corev1.PersistentVolume, error) {
	ref := &corev1.ObjectReference{Kind: "PersistentVolumeClaim", APIVersion: "v1", Namespace: pvc.Namespace, Name: pvc.Name,
		UID: pvc.UID, ResourceVersion: pvc.ResourceVersion}
	if r := pv.Spec.ClaimRef; r != nil && r.UID == pvc.UID {
		return pv, nil
	}
	upd := pv.DeepCopy()
	upd.Spec.ClaimRef = ref
	setAnnotation(&upd.ObjectMeta, boundByController, "yes")
	out, err := c.client.CoreV1().PersistentVolumes().Update(ctx, upd, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("claim volume %s: %w", pv.Name, err)
	}
	return out, nil
}

// provision makes the claim's local-path volume: a directory on node.
func (c *volumes) provision(ctx context.Context, pvc *corev1.PersistentVolumeClaim, sc *storagev1.StorageClass, node string) error {
	base := sc.Parameters["path"]
	if base == "" {
		base = apiserver.DefaultLocalPath
	}
	name := "pvc-" + string(pvc.UID)
	dir := corev1.HostPathDirectoryOrCreate
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{provisionedByAnnotation: sc.Provisioner}},
		Spec: corev1.PersistentVolumeSpec{
			Capacity:    corev1.ResourceList{corev1.ResourceStorage: pvc.Spec.Resources.Requests[corev1.ResourceStorage]},
			AccessModes: pvc.Spec.AccessModes, StorageClassName: sc.Name, PersistentVolumeReclaimPolicy: *sc.ReclaimPolicy,
			PersistentVolumeSource: corev1.PersistentVolumeSource{HostPath: &corev1.HostPathVolumeSource{
				Path: path.Join(base, fmt.Sprintf("%s_%s_%s", name, pvc.Namespace, pvc.Name)), Type: &dir}},
			ClaimRef: &corev1.ObjectReference{Kind: "PersistentVolumeClaim", APIVersion: "v1", Namespace: pvc.Namespace, Name: pvc.Name, UID: pvc.UID},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchExpressions: []corev1.NodeSelectorRequirement{{Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{node}}}}}}},
		},
	}
	if _, err := c.client.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("provision a volume for %s/%s: %w", pvc.Namespace, pvc.Name, err)
	}
	c.logf("claim %s/%s: provisioned %s on %s", pvc.Namespace, pvc.Name, name, node)
	if pvc.Annotations[provisionerAnnotation] == "" {
		upd := pvc.DeepCopy()
		setAnnotation(&upd.ObjectMeta, provisionerAnnotation, sc.Provisioner)
		if _, err := c.client.CoreV1().PersistentVolumeClaims(pvc.Namespace).Update(ctx, upd, metav1.UpdateOptions{}); err != nil && !apierrors.IsConflict(err) {
			return err
		}
	}
	return nil
}

// syncVolume keeps a volume's phase: Available without a claim, Bound to
// its claim, Released once the claim is gone (a local-path one is then
// its node's agent's to delete, when no pod uses it).
func (c *volumes) syncVolume(ctx context.Context, name string) error {
	pv, err := c.vols.Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	r := pv.Spec.ClaimRef
	if r == nil {
		return c.volumePhase(ctx, pv, corev1.VolumeAvailable, "")
	}
	pvc, err := c.claims.PersistentVolumeClaims(r.Namespace).Get(r.Name)
	switch {
	case apierrors.IsNotFound(err) && r.UID == "":
		return c.volumePhase(ctx, pv, corev1.VolumeAvailable, "") // waits for a claim of that name
	case apierrors.IsNotFound(err), err == nil && r.UID != "" && pvc.UID != r.UID:
		if pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimDelete && pv.Annotations[provisionedByAnnotation] != apiserver.LocalPathProvisioner {
			return c.volumePhase(ctx, pv, corev1.VolumeFailed, "no deleter for volumes not provisioned by "+apiserver.LocalPathProvisioner)
		}
		return c.volumePhase(ctx, pv, corev1.VolumeReleased, "")
	case err != nil:
		return err
	case pvc.Spec.VolumeName == pv.Name:
		return c.volumePhase(ctx, pv, corev1.VolumeBound, "")
	}
	return c.volumePhase(ctx, pv, corev1.VolumeAvailable, "") // claimed, not yet bound
}

func (c *volumes) volumePhase(ctx context.Context, pv *corev1.PersistentVolume, phase corev1.PersistentVolumePhase, msg string) error {
	if pv.Status.Phase == phase && pv.Status.Message == msg {
		return nil
	}
	upd := pv.DeepCopy()
	upd.Status.Phase, upd.Status.Message = phase, msg
	now := metav1.NewTime(time.Now())
	upd.Status.LastPhaseTransitionTime = &now
	_, err := c.client.CoreV1().PersistentVolumes().UpdateStatus(ctx, upd, metav1.UpdateOptions{})
	return err
}

func (c *volumes) claimStatus(ctx context.Context, pvc *corev1.PersistentVolumeClaim, phase corev1.PersistentVolumeClaimPhase, pv *corev1.PersistentVolume) error {
	st := pvc.Status.DeepCopy()
	st.Phase = phase
	if pv != nil {
		st.AccessModes = pv.Spec.AccessModes
		st.Capacity = corev1.ResourceList{corev1.ResourceStorage: pv.Spec.Capacity[corev1.ResourceStorage]}
	}
	if apiequality.Semantic.DeepEqual(st, &pvc.Status) {
		return nil
	}
	upd := pvc.DeepCopy()
	upd.Status = *st
	_, err := c.client.CoreV1().PersistentVolumeClaims(pvc.Namespace).UpdateStatus(ctx, upd, metav1.UpdateOptions{})
	return err
}

func setAnnotation(m *metav1.ObjectMeta, k, v string) {
	if m.Annotations == nil {
		m.Annotations = map[string]string{}
	}
	m.Annotations[k] = v
}
