package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	corelisters "k8s.io/client-go/listers/core/v1"
	storagelisters "k8s.io/client-go/listers/storage/v1"
	"k8s.io/client-go/tools/cache"
)

// claimState is what a pod's claims ask of the node it goes to.
type claimState struct {
	// why the pod can't be scheduled at all yet, "" if it can
	why string
	// bound are the volumes its bound claims have
	bound []*corev1.PersistentVolume
	// delayed are its claims that wait for a node to be chosen, and
	// selected the node already chosen for one of them
	delayed  []*corev1.PersistentVolumeClaim
	selected string
}

// schedulerVolumes is the scheduler's view of claims and volumes, as
// kube-scheduler's VolumeBinding plugin has.
type schedulerVolumes struct {
	claims  corelisters.PersistentVolumeClaimLister
	vols    corelisters.PersistentVolumeLister
	classes storagelisters.StorageClassLister
}

func newSchedulerVolumes(f informers.SharedInformerFactory, changed func()) (schedulerVolumes, error) {
	sv := schedulerVolumes{claims: f.Core().V1().PersistentVolumeClaims().Lister(), vols: f.Core().V1().PersistentVolumes().Lister(),
		classes: f.Storage().V1().StorageClasses().Lister()}
	h := cache.ResourceEventHandlerFuncs{AddFunc: func(any) { changed() }, UpdateFunc: func(any, any) { changed() }}
	if _, err := f.Core().V1().PersistentVolumeClaims().Informer().AddEventHandler(h); err != nil {
		return sv, err
	}
	_, err := f.Core().V1().PersistentVolumes().Informer().AddEventHandler(h)
	return sv, err
}

// state is what p's claims need: they must exist, an Immediate one must
// be bound, a bound one's volume decides the node.
func (sv schedulerVolumes) state(p *corev1.Pod) claimState {
	var st claimState
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		name := v.PersistentVolumeClaim.ClaimName
		pvc, err := sv.claims.PersistentVolumeClaims(p.Namespace).Get(name)
		switch {
		case err != nil:
			return claimState{why: fmt.Sprintf("persistentvolumeclaim %q not found", name)}
		case pvc.DeletionTimestamp != nil:
			return claimState{why: fmt.Sprintf("persistentvolumeclaim %q is being deleted", name)}
		case pvc.Spec.VolumeName != "":
			pv, err := sv.vols.Get(pvc.Spec.VolumeName)
			if err != nil {
				return claimState{why: fmt.Sprintf("persistentvolume %q not found", pvc.Spec.VolumeName)}
			}
			st.bound = append(st.bound, pv)
		case sv.delayed(pvc):
			st.delayed = append(st.delayed, pvc)
			if n := pvc.Annotations[SelectedNodeAnnotation]; n != "" {
				st.selected = n
			}
		default:
			return claimState{why: "pod has unbound immediate PersistentVolumeClaims"}
		}
	}
	return st
}

// delayed is whether the claim's class waits for its first consumer.
func (sv schedulerVolumes) delayed(pvc *corev1.PersistentVolumeClaim) bool {
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName == "" {
		return false
	}
	sc, err := sv.classes.Get(*pvc.Spec.StorageClassName)
	return err == nil && sc.VolumeBindingMode != nil && *sc.VolumeBindingMode == storagev1.VolumeBindingWaitForFirstConsumer
}

// allows is why the claims keep p off node n, "" if they don't.
func (st claimState) allows(n *corev1.Node) string {
	for _, pv := range st.bound {
		if !volumeOnNode(pv, n.Name) {
			return "node(s) had volume node affinity conflict"
		}
	}
	if st.selected != "" && st.selected != n.Name {
		return "node(s) didn't match the node selected for the pod's volumes"
	}
	return ""
}

// selectNode marks the pod's delayed claims for node: their provisioner
// (the volume controller) makes their volumes there, and the pod is
// bound once they are.
func (c *scheduler) selectNode(ctx context.Context, claims []*corev1.PersistentVolumeClaim, node string) error {
	for _, pvc := range claims {
		if pvc.Annotations[SelectedNodeAnnotation] == node {
			continue
		}
		upd := pvc.DeepCopy()
		setAnnotation(&upd.ObjectMeta, SelectedNodeAnnotation, node)
		_, err := c.client.CoreV1().PersistentVolumeClaims(pvc.Namespace).Update(ctx, upd, metav1.UpdateOptions{})
		if err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			return fmt.Errorf("select node %s for claim %s: %w", node, pvc.Name, err)
		}
	}
	return nil
}
