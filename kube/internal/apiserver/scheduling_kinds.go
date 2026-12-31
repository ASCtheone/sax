package apiserver

import (
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// PriorityClasses (scheduling.k8s.io/v1), with the two system classes
// every cluster has, and the priority admission of pods.
func init() {
	register(priorityClasses)
	registerInit(func(s *Server) error { return s.ensureObjects(s.priorityClassResource(), systemPriorityClasses()...) })
}

// The priorities Kubernetes reserves: user classes are at most
// highestUserPriority; the system ones are above it.
const (
	highestUserPriority   = 1000000000
	systemClusterCritical = "system-cluster-critical"
	systemNodeCritical    = "system-node-critical"
)

var systemPriorities = map[string]int32{systemClusterCritical: 2 * highestUserPriority, systemNodeCritical: 2*highestUserPriority + 1000}

func systemPriorityClasses() []runtime.Object {
	return []runtime.Object{
		&schedulingv1.PriorityClass{ObjectMeta: metav1.ObjectMeta{Name: systemClusterCritical}, Value: systemPriorities[systemClusterCritical],
			Description: "Used for system critical pods that must run in the cluster, but can be moved to another node if necessary."},
		&schedulingv1.PriorityClass{ObjectMeta: metav1.ObjectMeta{Name: systemNodeCritical}, Value: systemPriorities[systemNodeCritical],
			Description: "Used for system critical pods that must not be moved from their current node."},
	}
}

func (s *Server) priorityClassResource() *resource {
	return s.byGV[schedulingv1.SchemeGroupVersion]["priorityclasses"]
}

func priorityClasses() *resource {
	return &resource{
		gvk:    schedulingv1.SchemeGroupVersion.WithKind("PriorityClass"),
		plural: "priorityclasses", singular: "priorityclass", shortNames: []string{"pc"},
		newObj:    func() runtime.Object { return &schedulingv1.PriorityClass{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare: func(obj, _ runtime.Object) {
			if pc := obj.(*schedulingv1.PriorityClass); pc.PreemptionPolicy == nil {
				p := corev1.PreemptLowerPriority
				pc.PreemptionPolicy = &p
			}
		},
		admit:       admitPriorityClass,
		validate:    validatePriorityClass,
		admitDelete: refuseSystemPriorityClass,
		columns: []metav1.TableColumnDefinition{
			{Name: "Value", Type: "integer", Description: "The priority of its pods."},
			{Name: "Global-Default", Type: "boolean", Description: "Whether pods without a class get this one."},
			{Name: "PreemptionPolicy", Type: "string", Description: "Whether its pods preempt others."},
		},
		cells: func(obj runtime.Object) []any {
			pc := obj.(*schedulingv1.PriorityClass)
			return []any{int64(pc.Value), pc.GlobalDefault, string(deref(pc.PreemptionPolicy))}
		},
	}
}

func validatePriorityClass(obj, old runtime.Object) field.ErrorList {
	pc := obj.(*schedulingv1.PriorityClass)
	var errs field.ErrorList
	if want, ok := systemPriorities[pc.Name]; ok {
		if pc.Value != want {
			errs = append(errs, field.Forbidden(field.NewPath("value"), fmt.Sprintf("value of %s must be %d", pc.Name, want)))
		}
	} else if strings.HasPrefix(pc.Name, "system-") {
		errs = append(errs, field.Forbidden(field.NewPath("metadata", "name"), "priority class names with 'system-' prefix are reserved"))
	} else if pc.Value > highestUserPriority {
		errs = append(errs, field.Forbidden(field.NewPath("value"), fmt.Sprintf("maximum allowed value of a user defined priority is %d", highestUserPriority)))
	}
	if p := pc.PreemptionPolicy; p != nil && *p != corev1.PreemptLowerPriority && *p != corev1.PreemptNever {
		errs = append(errs, field.NotSupported(field.NewPath("preemptionPolicy"), *p, []corev1.PreemptionPolicy{corev1.PreemptLowerPriority, corev1.PreemptNever}))
	}
	if o, ok := old.(*schedulingv1.PriorityClass); ok {
		errs = append(errs, immutable(o.Value != pc.Value, field.NewPath("value"), pc.Value)...)
		errs = append(errs, immutable(deref(o.PreemptionPolicy) != deref(pc.PreemptionPolicy), field.NewPath("preemptionPolicy"), deref(pc.PreemptionPolicy))...)
	}
	return errs
}

// admitPriorityClass allows one global default, as Kubernetes' Priority
// admission does.
func admitPriorityClass(s *Server, obj, _ runtime.Object) error {
	pc := obj.(*schedulingv1.PriorityClass)
	if !pc.GlobalDefault {
		return nil
	}
	def, err := s.defaultPriorityClass()
	if err != nil {
		return err
	}
	if def != nil && def.Name != pc.Name {
		return apierrors.NewForbidden(schedulingv1.Resource("priorityclasses"), pc.Name,
			fmt.Errorf("PriorityClass %v is already marked as default. Only one default can exist", def.Name))
	}
	return nil
}

func refuseSystemPriorityClass(obj runtime.Object) error {
	pc := obj.(*schedulingv1.PriorityClass)
	if _, ok := systemPriorities[pc.Name]; ok {
		return apierrors.NewForbidden(schedulingv1.Resource("priorityclasses"), pc.Name, errors.New("this is a system priority class and cannot be deleted"))
	}
	return nil
}

// defaultPriorityClass is the global default class, if there is one (the
// lowest valued, should there be several).
func (s *Server) defaultPriorityClass() (*schedulingv1.PriorityClass, error) {
	res := s.priorityClassResource()
	page, err := s.collect(target{res: res}, selector{labels: labels.Everything(), fields: fields.Everything(), res: res}, 0, "", 0)
	if err != nil {
		return nil, err
	}
	var def *schedulingv1.PriorityClass
	for _, obj := range page.items {
		if pc := obj.(*schedulingv1.PriorityClass); pc.GlobalDefault && (def == nil || pc.Value < def.Value) {
			def = pc
		}
	}
	return def, nil
}

// admitPodPriority resolves a new pod's priority from its class, as
// Kubernetes' Priority admission does: the global default (or 0) when it
// names none; refused when the class doesn't exist or the pod's own
// priority differs from it.
func (s *Server) admitPodPriority(p *corev1.Pod) error {
	forbid := func(err error) error { return apierrors.NewForbidden(corev1.Resource("pods"), p.Name, err) }
	var priority int32
	policy := corev1.PreemptLowerPriority
	preemption := &policy
	if p.Spec.PriorityClassName == "" {
		def, err := s.defaultPriorityClass()
		if err != nil {
			return err
		}
		if def != nil {
			p.Spec.PriorityClassName, priority, preemption = def.Name, def.Value, def.PreemptionPolicy
		}
	} else {
		obj, err := s.loadObject(s.priorityClassResource(), "", p.Spec.PriorityClassName)
		if apierrors.IsNotFound(err) {
			return forbid(fmt.Errorf("no PriorityClass with name %v was found", p.Spec.PriorityClassName))
		}
		if err != nil {
			return err
		}
		pc := obj.(*schedulingv1.PriorityClass)
		priority, preemption = pc.Value, pc.PreemptionPolicy
	}
	if p.Spec.Priority != nil && *p.Spec.Priority != priority {
		return forbid(fmt.Errorf("the integer value of priority (%d) must not be provided in pod spec; priority admission controller computed %d from the given PriorityClass name", *p.Spec.Priority, priority))
	}
	p.Spec.Priority = &priority
	if preemption != nil {
		if p.Spec.PreemptionPolicy != nil && *p.Spec.PreemptionPolicy != *preemption {
			return forbid(fmt.Errorf("the string value of PreemptionPolicy (%s) must not be provided in pod spec; priority admission controller computed %s from the given PriorityClass name", *p.Spec.PreemptionPolicy, *preemption))
		}
		p.Spec.PreemptionPolicy = preemption
	}
	return nil
}
