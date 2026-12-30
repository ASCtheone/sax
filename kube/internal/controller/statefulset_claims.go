package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// claimName is the claim of a StatefulSet's pod n from template t, as
// Kubernetes names it: <template>-<set>-<n>.
func claimName(t *corev1.PersistentVolumeClaim, set *appsv1.StatefulSet, n int) string {
	return fmt.Sprintf("%s-%s-%d", t.Name, set.Name, n)
}

// withClaims points the pod's volumes named as the set's claim
// templates at its own claims.
func withClaims(p *corev1.Pod, set *appsv1.StatefulSet, n int) {
	for i := range set.Spec.VolumeClaimTemplates {
		t := &set.Spec.VolumeClaimTemplates[i]
		vol := corev1.Volume{Name: t.Name, VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName(t, set, n)}}}
		replaced := false
		for j := range p.Spec.Volumes {
			if p.Spec.Volumes[j].Name == t.Name {
				p.Spec.Volumes[j], replaced = vol, true
			}
		}
		if !replaced {
			p.Spec.Volumes = append(p.Spec.Volumes, vol)
		}
	}
}

// ensureClaims makes pod n's claims that aren't there. A set whose
// policy deletes them with it owns them.
func (s *stsSync) ensureClaims(ctx context.Context, n int) error {
	set := s.set
	for i := range set.Spec.VolumeClaimTemplates {
		t := &set.Spec.VolumeClaimTemplates[i]
		name := claimName(t, set, n)
		if _, err := s.c.client.CoreV1().PersistentVolumeClaims(set.Namespace).Get(ctx, name, metav1.GetOptions{}); err == nil {
			continue
		} else if !apierrors.IsNotFound(err) {
			return fmt.Errorf("claim %s: %w", name, err)
		}
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: set.Namespace, Labels: map[string]string{}, Annotations: t.Annotations},
			Spec:       *t.Spec.DeepCopy(),
		}
		for k, v := range t.Labels {
			pvc.Labels[k] = v
		}
		if set.Spec.Selector != nil {
			for k, v := range set.Spec.Selector.MatchLabels {
				pvc.Labels[k] = v
			}
		}
		if rp := set.Spec.PersistentVolumeClaimRetentionPolicy; rp != nil && rp.WhenDeleted == appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
			pvc.OwnerReferences = []metav1.OwnerReference{ownerRef(set, stsKind)}
			pvc.OwnerReferences[0].Controller = nil
		}
		if _, err := s.c.client.CoreV1().PersistentVolumeClaims(set.Namespace).Create(ctx, pvc, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create claim %s: %w", name, err)
		}
	}
	return nil
}

// condemnClaims, before a scaled-away pod goes, makes it own its claims
// if the set's policy deletes them on scale down: they go with it.
func (s *stsSync) condemnClaims(ctx context.Context, p *corev1.Pod) error {
	rp := s.set.Spec.PersistentVolumeClaimRetentionPolicy
	if rp == nil || rp.WhenScaled != appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
		return nil
	}
	n := ordinal(s.set.Name, p.Name)
	if n < 0 {
		return nil
	}
	for i := range s.set.Spec.VolumeClaimTemplates {
		name := claimName(&s.set.Spec.VolumeClaimTemplates[i], s.set, n)
		pvc, err := s.c.client.CoreV1().PersistentVolumeClaims(s.set.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return fmt.Errorf("claim %s: %w", name, err)
		}
		if ownedBy(pvc, p.UID) {
			continue
		}
		upd := pvc.DeepCopy()
		upd.OwnerReferences = append(upd.OwnerReferences, metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: p.Name, UID: p.UID})
		if _, err := s.c.client.CoreV1().PersistentVolumeClaims(s.set.Namespace).Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("claim %s: %w", name, err)
		}
	}
	return nil
}

func ownedBy(o metav1.Object, uid types.UID) bool {
	for _, r := range o.GetOwnerReferences() {
		if r.UID == uid {
			return true
		}
	}
	return false
}
