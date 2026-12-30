package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
)

// revisionLabel is a ControllerRevision's hash, and on DaemonSet and
// StatefulSet pods, the revision they are from.
const revisionLabel = appsv1.ControllerRevisionHashLabelKey

// history keeps a DaemonSet's or StatefulSet's ControllerRevisions: one
// per template it had, the current one the newest, as Kubernetes does;
// kubectl rollout history and undo read them.
type history struct {
	client kubernetes.Interface
	lister appslisters.ControllerRevisionLister
}

// historyOwner is what history needs of the workload.
type historyOwner struct {
	obj        metav1.Object
	kind       schema.GroupVersionKind
	template   *corev1.PodTemplateSpec
	collisions *int32
	limit      *int32
	// collided bumps the owner's collision count in its status
	collided func(ctx context.Context, count int32) error
}

// revisionData is a ControllerRevision's data for the template, as
// Kubernetes writes it: the patch that rolls the owner back to it.
func revisionData(t *corev1.PodTemplateSpec) (runtime.RawExtension, error) {
	b, err := json.Marshal(t)
	if err != nil {
		return runtime.RawExtension{}, err
	}
	var tmpl map[string]any
	if err := json.Unmarshal(b, &tmpl); err != nil {
		return runtime.RawExtension{}, err
	}
	tmpl["$patch"] = "replace"
	raw, err := json.Marshal(map[string]any{"spec": map[string]any{"template": tmpl}})
	return runtime.RawExtension{Raw: raw}, err
}

// revisionTemplate is the template a ControllerRevision holds.
func revisionTemplate(cr *appsv1.ControllerRevision) (*corev1.PodTemplateSpec, error) {
	var data struct {
		Spec struct {
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(cr.Data.Raw, &data); err != nil {
		return nil, fmt.Errorf("revision %s: %w", cr.Name, err)
	}
	return &data.Spec.Template, nil
}

// owned are the owner's revisions, oldest first.
func (h history) owned(o historyOwner) ([]*appsv1.ControllerRevision, error) {
	all, err := h.lister.ControllerRevisions(o.obj.GetNamespace()).List(labels.Everything())
	if err != nil {
		return nil, err
	}
	var mine []*appsv1.ControllerRevision
	for _, cr := range all {
		if ref := metav1.GetControllerOfNoCopy(cr); ref != nil && ref.UID == o.obj.GetUID() {
			mine = append(mine, cr)
		}
	}
	slices.SortFunc(mine, func(a, b *appsv1.ControllerRevision) int { return int(a.Revision - b.Revision) })
	return mine, nil
}

// sync makes sure the owner's template has the newest revision, and drops
// the oldest past its limit that aren't live (by name). It returns the
// template's revision and all the owner's revisions, oldest first.
func (h history) sync(ctx context.Context, o historyOwner, live map[string]bool) (*appsv1.ControllerRevision, []*appsv1.ControllerRevision, error) {
	mine, err := h.owned(o)
	if err != nil {
		return nil, nil, err
	}
	next := int64(1)
	if len(mine) > 0 {
		next = mine[len(mine)-1].Revision + 1
	}
	hash := templateHash(o.template, o.collisions)
	data, err := revisionData(o.template)
	if err != nil {
		return nil, nil, err
	}
	ns, name := o.obj.GetNamespace(), o.obj.GetName()+"-"+hash
	var cur *appsv1.ControllerRevision
	switch i := slices.IndexFunc(mine, func(cr *appsv1.ControllerRevision) bool { return cr.Name == name }); {
	case i < 0:
		cr := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{revisionLabel: hash},
				OwnerReferences: []metav1.OwnerReference{ownerRef(o.obj, o.kind)}},
			Data: data, Revision: next,
		}
		for k, v := range o.template.Labels {
			cr.Labels[k] = v
		}
		cur, err = h.client.AppsV1().ControllerRevisions(ns).Create(ctx, cr, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) { // another owner's, or a hash collision
			return nil, nil, h.collide(ctx, o)
		} else if err != nil {
			return nil, nil, fmt.Errorf("create revision %s: %w", name, err)
		}
		mine = append(mine, cur)
	case string(mine[i].Data.Raw) != string(data.Raw):
		return nil, nil, h.collide(ctx, o)
	case i != len(mine)-1: // rolled back to it: it is the newest again
		upd := mine[i].DeepCopy()
		upd.Revision = next
		if cur, err = h.client.AppsV1().ControllerRevisions(ns).Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
			return nil, nil, fmt.Errorf("renumber revision %s: %w", name, err)
		}
		mine = append(slices.Delete(mine, i, i+1), cur)
	default:
		cur = mine[i]
	}
	live[cur.Name] = true
	return cur, mine, h.trim(ctx, o, mine, live)
}

func (h history) collide(ctx context.Context, o historyOwner) error {
	n := int32(1)
	if o.collisions != nil {
		n = *o.collisions + 1
	}
	if err := o.collided(ctx, n); err != nil {
		return err
	}
	return fmt.Errorf("%s %s/%s: revision name collision, retrying with collision count %d", o.kind.Kind, o.obj.GetNamespace(), o.obj.GetName(), n)
}

func (h history) trim(ctx context.Context, o historyOwner, revs []*appsv1.ControllerRevision, live map[string]bool) error {
	limit := 10
	if o.limit != nil {
		limit = int(*o.limit)
	}
	var old []*appsv1.ControllerRevision
	for _, cr := range revs {
		if !live[cr.Name] {
			old = append(old, cr)
		}
	}
	for _, cr := range old[:max(0, len(old)-limit)] {
		if err := h.client.AppsV1().ControllerRevisions(cr.Namespace).Delete(ctx, cr.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete revision %s: %w", cr.Name, err)
		}
	}
	return nil
}
