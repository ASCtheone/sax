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
	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
)

var dsKind = appsv1.SchemeGroupVersion.WithKind("DaemonSet")

// dsHashLabel names the ControllerRevision a DaemonSet's pod is from.
const dsHashLabel = appsv1.DefaultDaemonSetUniqueLabelKey

// daemonTolerations are what Kubernetes gives every daemon pod: it stays
// on a node that is not ready, unreachable, under pressure or cordoned.
func daemonTolerations(hostNetwork bool) []corev1.Toleration {
	t := []corev1.Toleration{
		{Key: corev1.TaintNodeNotReady, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute},
		{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute},
		{Key: corev1.TaintNodeDiskPressure, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
		{Key: corev1.TaintNodeMemoryPressure, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
		{Key: corev1.TaintNodePIDPressure, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
		{Key: corev1.TaintNodeUnschedulable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
	}
	if hostNetwork {
		t = append(t, corev1.Toleration{Key: corev1.TaintNodeNetworkUnavailable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule})
	}
	return t
}

// daemonPod is the DaemonSet's pod for node, from its template: pinned to
// the node by a required node affinity on its name, which the scheduler
// honors, as Kubernetes does.
func daemonPod(ds *appsv1.DaemonSet, node, hash string) *corev1.Pod {
	t := ds.Spec.Template.DeepCopy()
	labels := map[string]string{}
	for k, v := range t.Labels {
		labels[k] = v
	}
	labels[dsHashLabel] = hash
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: ds.Name + "-", Namespace: ds.Namespace, Labels: labels,
			Annotations: t.Annotations, OwnerReferences: []metav1.OwnerReference{ownerRef(ds, dsKind)}},
		Spec: t.Spec,
	}
	pinToNode(&p.Spec, node)
	for _, tol := range daemonTolerations(p.Spec.HostNetwork) {
		if !slices.ContainsFunc(p.Spec.Tolerations, func(have corev1.Toleration) bool { return have.MatchToleration(&tol) }) {
			p.Spec.Tolerations = append(p.Spec.Tolerations, tol)
		}
	}
	return p
}

// pinToNode sets the pod's required node affinity to node, by name,
// keeping its other required terms' expressions.
func pinToNode(spec *corev1.PodSpec, node string) {
	pin := []corev1.NodeSelectorRequirement{{Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpIn, Values: []string{node}}}
	if spec.Affinity == nil {
		spec.Affinity = &corev1.Affinity{}
	}
	if spec.Affinity.NodeAffinity == nil {
		spec.Affinity.NodeAffinity = &corev1.NodeAffinity{}
	}
	na := spec.Affinity.NodeAffinity
	if na.RequiredDuringSchedulingIgnoredDuringExecution == nil || len(na.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms) == 0 {
		na.RequiredDuringSchedulingIgnoredDuringExecution = &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: pin}}}
		return
	}
	terms := na.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	for i := range terms {
		terms[i].MatchFields = pin
	}
}

// podNode is the node a daemon pod is for: where it runs, or before it is
// scheduled, the node its affinity pins it to.
func podNode(p *corev1.Pod) string {
	if p.Spec.NodeName != "" {
		return p.Spec.NodeName
	}
	a := p.Spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return ""
	}
	for _, term := range a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		for _, f := range term.MatchFields {
			if f.Key == metav1.ObjectNameField && f.Operator == corev1.NodeSelectorOpIn && len(f.Values) == 1 {
				return f.Values[0]
			}
		}
	}
	return ""
}

// placement is whether the DaemonSet should start its pod on node, and
// whether a pod already there may stay: a NoSchedule taint it doesn't
// tolerate keeps new pods off, a NoExecute one removes them.
func placement(ds *appsv1.DaemonSet, node *corev1.Node) (run, stay bool) {
	p := daemonPod(ds, node.Name, "")
	if ok, _ := nodeaffinity.GetRequiredNodeAffinity(p).Match(node); !ok {
		return false, false
	}
	untolerated := func(effects ...corev1.TaintEffect) bool {
		_, bad := corev1helpers.FindMatchingUntoleratedTaint(klog.Background(), node.Spec.Taints, p.Spec.Tolerations,
			func(t *corev1.Taint) bool { return slices.Contains(effects, t.Effect) }, false)
		return bad
	}
	if untolerated(corev1.TaintEffectNoExecute) {
		return false, false
	}
	return !untolerated(corev1.TaintEffectNoSchedule), true
}

// revisionData is a ControllerRevision's data for the template, as
// Kubernetes writes it: the patch that rolls a DaemonSet back to it.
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

// history makes sure the DaemonSet's template has a ControllerRevision,
// the newest, and drops the oldest past its revisionHistoryLimit that no
// pod still runs. It returns the template's hash.
func (c *daemonSets) history(ctx context.Context, ds *appsv1.DaemonSet, pods []*corev1.Pod) (string, error) {
	all, err := c.revisions.ControllerRevisions(ds.Namespace).List(labels.Everything())
	if err != nil {
		return "", err
	}
	var mine []*appsv1.ControllerRevision
	for _, cr := range all {
		if ref := metav1.GetControllerOfNoCopy(cr); ref != nil && ref.UID == ds.UID {
			mine = append(mine, cr)
		}
	}
	slices.SortFunc(mine, func(a, b *appsv1.ControllerRevision) int { return int(a.Revision - b.Revision) })
	next := int64(1)
	if len(mine) > 0 {
		next = mine[len(mine)-1].Revision + 1
	}
	hash := templateHash(&ds.Spec.Template, ds.Status.CollisionCount)
	data, err := revisionData(&ds.Spec.Template)
	if err != nil {
		return "", err
	}
	name := ds.Name + "-" + hash
	cur := slices.IndexFunc(mine, func(cr *appsv1.ControllerRevision) bool { return cr.Name == name })
	switch {
	case cur < 0:
		cr := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ds.Namespace, Labels: map[string]string{dsHashLabel: hash},
				OwnerReferences: []metav1.OwnerReference{ownerRef(ds, dsKind)}},
			Data: data, Revision: next,
		}
		for k, v := range ds.Spec.Template.Labels {
			cr.Labels[k] = v
		}
		_, err := c.client.AppsV1().ControllerRevisions(ds.Namespace).Create(ctx, cr, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) { // another DaemonSet's, or a hash collision
			return "", c.collided(ctx, ds)
		} else if err != nil {
			return "", fmt.Errorf("create revision %s: %w", name, err)
		}
	case string(mine[cur].Data.Raw) != string(data.Raw):
		return "", c.collided(ctx, ds)
	case cur != len(mine)-1: // rolled back to it: it is the newest again
		upd := mine[cur].DeepCopy()
		upd.Revision = next
		if _, err := c.client.AppsV1().ControllerRevisions(ds.Namespace).Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
			return "", fmt.Errorf("renumber revision %s: %w", name, err)
		}
		mine = append(slices.Delete(mine, cur, cur+1), upd)
	}
	return hash, c.trimHistory(ctx, ds, mine, hash, pods)
}

func (c *daemonSets) collided(ctx context.Context, ds *appsv1.DaemonSet) error {
	upd := ds.DeepCopy()
	n := int32(1)
	if upd.Status.CollisionCount != nil {
		n = *upd.Status.CollisionCount + 1
	}
	upd.Status.CollisionCount = &n
	if _, err := c.client.AppsV1().DaemonSets(ds.Namespace).UpdateStatus(ctx, upd, metav1.UpdateOptions{}); err != nil {
		return err
	}
	return fmt.Errorf("daemonset %s: revision name collision, retrying with collision count %d", key(ds), n)
}

func (c *daemonSets) trimHistory(ctx context.Context, ds *appsv1.DaemonSet, revs []*appsv1.ControllerRevision, hash string, pods []*corev1.Pod) error {
	limit := 10
	if ds.Spec.RevisionHistoryLimit != nil {
		limit = int(*ds.Spec.RevisionHistoryLimit)
	}
	live := map[string]bool{hash: true}
	for _, p := range pods {
		live[p.Labels[dsHashLabel]] = true
	}
	var old []*appsv1.ControllerRevision
	for _, cr := range revs {
		if !live[cr.Labels[dsHashLabel]] {
			old = append(old, cr)
		}
	}
	for _, cr := range old[:max(0, len(old)-limit)] {
		if err := c.client.AppsV1().ControllerRevisions(ds.Namespace).Delete(ctx, cr.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete revision %s: %w", cr.Name, err)
		}
	}
	return nil
}
