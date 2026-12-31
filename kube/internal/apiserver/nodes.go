package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/store"
)

// roleLabel prefixes a node's roles, as kubectl shows them.
const roleLabel = "node-role.kubernetes.io/"

var taintEffects = sets.New(corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule, corev1.TaintEffectNoExecute)

// nodes are the machines pods run on: each node agent registers and
// reports its own.
func nodes() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("Node"),
		plural: "nodes", singular: "node", shortNames: []string{"no"},
		newObj:    func() runtime.Object { return &corev1.Node{} },
		validName: apivalidation.NameIsDNSSubdomain,
		// the agent creates its node with its status
		status: true, statusOnCreate: true,
		handlers: map[string]handler{"proxy": serveProxy},
		prepare:  func(runtime.Object, runtime.Object) {},
		validate: func(obj, old runtime.Object) field.ErrorList {
			var errs field.ErrorList
			n := obj.(*corev1.Node)
			errs = append(errs, validatePodCIDRs(n, old)...)
			for i, t := range n.Spec.Taints {
				p := field.NewPath("spec", "taints").Index(i)
				if t.Key == "" {
					errs = append(errs, field.Required(p.Child("key"), ""))
				}
				if !taintEffects.Has(t.Effect) {
					errs = append(errs, field.NotSupported(p.Child("effect"), t.Effect, sets.List(taintEffects)))
				}
			}
			return errs
		},
		fields: func(obj runtime.Object) fields.Set {
			return fields.Set{"spec.unschedulable": strconv.FormatBool(obj.(*corev1.Node).Spec.Unschedulable)}
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Status", Type: "string", Description: "Whether the node is ready, and schedulable."},
			{Name: "Roles", Type: "string", Description: "The node's roles."},
			{Name: "Version", Type: "string", Description: "The node agent's version."},
		},
		cells: func(obj runtime.Object) []any {
			n := obj.(*corev1.Node)
			return []any{nodeStatus(n), nodeRoles(n), n.Status.NodeInfo.KubeletVersion}
		},
	}
}

// validatePodCIDRs checks a node's pod CIDRs: networks, podCIDR the
// first of podCIDRs, and fixed once set.
func validatePodCIDRs(n *corev1.Node, old runtime.Object) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	for i, c := range n.Spec.PodCIDRs {
		if _, err := netip.ParsePrefix(c); err != nil {
			errs = append(errs, field.Invalid(spec.Child("podCIDRs").Index(i), c, "must be a CIDR"))
		}
	}
	if n.Spec.PodCIDR != "" {
		if _, err := netip.ParsePrefix(n.Spec.PodCIDR); err != nil {
			errs = append(errs, field.Invalid(spec.Child("podCIDR"), n.Spec.PodCIDR, "must be a CIDR"))
		}
		if len(n.Spec.PodCIDRs) > 0 && n.Spec.PodCIDRs[0] != n.Spec.PodCIDR {
			errs = append(errs, field.Invalid(spec.Child("podCIDRs").Index(0), n.Spec.PodCIDRs[0], "must match spec.podCIDR"))
		}
	}
	if o, ok := old.(*corev1.Node); ok && o.Spec.PodCIDR != "" && o.Spec.PodCIDR != n.Spec.PodCIDR {
		errs = append(errs, field.Forbidden(spec.Child("podCIDR"), "node updates may not change podCIDR except from \"\" to valid"))
	}
	return errs
}

// nodeStatus is kubectl's STATUS: Ready, NotReady for any other Ready
// condition (False or Unknown), Unknown without one.
func nodeStatus(n *corev1.Node) string {
	st := "Unknown"
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			st = "NotReady"
			if c.Status == corev1.ConditionTrue {
				st = "Ready"
			}
		}
	}
	if n.Spec.Unschedulable {
		st += ",SchedulingDisabled"
	}
	return st
}

func nodeRoles(n *corev1.Node) string {
	var roles []string
	for k := range n.Labels {
		if r, ok := strings.CutPrefix(k, roleLabel); ok && r != "" {
			roles = append(roles, r)
		}
	}
	if len(roles) == 0 {
		return "<none>"
	}
	slices.Sort(roles)
	return strings.Join(roles, ",")
}

// bind is pods/binding: the scheduler assigns a pod to a node, once.
func (s *Server) bind(w http.ResponseWriter, r *http.Request, t target) {
	o, err := parseWriteOptions(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	body, err := bodyJSON(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	var b corev1.Binding
	if err := json.Unmarshal(body, &b); err != nil {
		writeStatus(w, apierrors.NewBadRequest("decode the Binding: "+err.Error()))
		return
	}
	if err := s.assign(t, &b, o); err != nil {
		writeStatus(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess, Code: http.StatusCreated})
}

// assign sets the pod's node from b, with a PodScheduled condition.
func (s *Server) assign(t target, b *corev1.Binding, o writeOptions) error {
	gk := corev1.SchemeGroupVersion.WithKind("Binding").GroupKind()
	switch {
	case b.Name != "" && b.Name != t.name:
		return apierrors.NewBadRequest(fmt.Sprintf("the binding's name (%s) does not match the pod's (%s)", b.Name, t.name))
	case b.Target.Name == "":
		return apierrors.NewInvalid(gk, t.name, field.ErrorList{field.Required(field.NewPath("target", "name"), "")})
	case b.Target.Kind != "" && b.Target.Kind != "Node":
		return apierrors.NewInvalid(gk, t.name, field.ErrorList{field.NotSupported(field.NewPath("target", "kind"), b.Target.Kind, []string{"Node"})})
	}
	key := t.res.key(t.ns, t.name)
	for range maxRetries {
		kv, err := s.st.Get(key)
		if err != nil {
			return storeErr(t, t.name, err)
		}
		obj, err := t.res.decodeStored(kv)
		if err != nil {
			return apierrors.NewInternalError(err)
		}
		p := obj.(*corev1.Pod)
		switch {
		case b.UID != "" && b.UID != p.UID:
			return apierrors.NewConflict(t.res.groupResource(), t.name, errors.New("the pod's UID changed"))
		case p.Spec.NodeName != "":
			return apierrors.NewConflict(t.res.groupResource(), t.name, fmt.Errorf("pod %s is already assigned to node %q", t.name, p.Spec.NodeName))
		case p.DeletionTimestamp != nil:
			return apierrors.NewConflict(t.res.groupResource(), t.name, errors.New("the pod is being deleted"))
		}
		if o.dryRun {
			return nil
		}
		p.Spec.NodeName = b.Target.Name
		setPodCondition(p, corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionTrue,
			LastTransitionTime: metav1.NewTime(s.now().Truncate(time.Second))})
		data, err := encodeStored(p)
		if err != nil {
			return apierrors.NewInternalError(err)
		}
		if _, err = s.st.Update(key, data, kv.ModRevision); !errors.Is(err, store.ErrConflict) {
			if err != nil {
				return storeErr(t, t.name, err)
			}
			return nil
		}
	}
	return storeErr(t, t.name, store.ErrConflict)
}

// setPodCondition sets c, replacing the pod's condition of its type.
func setPodCondition(p *corev1.Pod, c corev1.PodCondition) {
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == c.Type {
			p.Status.Conditions[i] = c
			return
		}
	}
	p.Status.Conditions = append(p.Status.Conditions, c)
}
