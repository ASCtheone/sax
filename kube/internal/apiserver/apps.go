package apiserver

import (
	"fmt"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// Kubernetes' apps/v1 defaults.
const (
	defaultRevisionHistory  = 10
	defaultProgressDeadline = 600
)

var defaultSurge = intstr.FromString("25%")

func deployments() *resource {
	return &resource{
		gvk:    appsv1.SchemeGroupVersion.WithKind("Deployment"),
		plural: "deployments", singular: "deployment", namespaced: true, shortNames: []string{"deploy"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &appsv1.Deployment{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		scale: &scaler{
			get: func(obj runtime.Object) (int32, int32, string) {
				d := obj.(*appsv1.Deployment)
				return *d.Spec.Replicas, d.Status.Replicas, selectorString(d.Spec.Selector)
			},
			set: func(obj runtime.Object, n int32) { obj.(*appsv1.Deployment).Spec.Replicas = &n },
		},
		prepare: func(obj, _ runtime.Object) {
			d := obj.(*appsv1.Deployment)
			defaultReplicas(&d.Spec.Replicas)
			defaultPodSpec(&d.Spec.Template.Spec)
			s := &d.Spec.Strategy
			if s.Type == "" {
				s.Type = appsv1.RollingUpdateDeploymentStrategyType
			}
			if s.Type == appsv1.RollingUpdateDeploymentStrategyType {
				if s.RollingUpdate == nil {
					s.RollingUpdate = &appsv1.RollingUpdateDeployment{}
				}
				if s.RollingUpdate.MaxSurge == nil {
					s.RollingUpdate.MaxSurge = &defaultSurge
				}
				if s.RollingUpdate.MaxUnavailable == nil {
					s.RollingUpdate.MaxUnavailable = &defaultSurge
				}
			}
			if d.Spec.RevisionHistoryLimit == nil {
				n := int32(defaultRevisionHistory)
				d.Spec.RevisionHistoryLimit = &n
			}
			if d.Spec.ProgressDeadlineSeconds == nil {
				n := int32(defaultProgressDeadline)
				d.Spec.ProgressDeadlineSeconds = &n
			}
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			d := obj.(*appsv1.Deployment)
			spec := field.NewPath("spec")
			errs := validateWorkload(d.Spec.Replicas, d.Spec.Selector, &d.Spec.Template, spec)
			errs = append(errs, validateStrategy(&d.Spec.Strategy, spec.Child("strategy"))...)
			if o, ok := old.(*appsv1.Deployment); ok && !apiequality.Semantic.DeepEqual(o.Spec.Selector, d.Spec.Selector) {
				errs = append(errs, field.Invalid(spec.Child("selector"), d.Spec.Selector, "field is immutable"))
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Ready", Type: "string", Description: "Ready replicas, of those wanted."},
			{Name: "Up-to-date", Type: "integer", Description: "Replicas with the current template."},
			{Name: "Available", Type: "integer", Description: "Replicas available to users."},
		},
		cells: func(obj runtime.Object) []any {
			d := obj.(*appsv1.Deployment)
			return []any{fmt.Sprintf("%d/%d", d.Status.ReadyReplicas, *d.Spec.Replicas), d.Status.UpdatedReplicas, d.Status.AvailableReplicas}
		},
	}
}

func replicaSets() *resource {
	return &resource{
		gvk:    appsv1.SchemeGroupVersion.WithKind("ReplicaSet"),
		plural: "replicasets", singular: "replicaset", namespaced: true, shortNames: []string{"rs"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &appsv1.ReplicaSet{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		scale: &scaler{
			get: func(obj runtime.Object) (int32, int32, string) {
				rs := obj.(*appsv1.ReplicaSet)
				return *rs.Spec.Replicas, rs.Status.Replicas, selectorString(rs.Spec.Selector)
			},
			set: func(obj runtime.Object, n int32) { obj.(*appsv1.ReplicaSet).Spec.Replicas = &n },
		},
		prepare: func(obj, _ runtime.Object) {
			rs := obj.(*appsv1.ReplicaSet)
			defaultReplicas(&rs.Spec.Replicas)
			defaultPodSpec(&rs.Spec.Template.Spec)
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			rs := obj.(*appsv1.ReplicaSet)
			spec := field.NewPath("spec")
			errs := validateWorkload(rs.Spec.Replicas, rs.Spec.Selector, &rs.Spec.Template, spec)
			if o, ok := old.(*appsv1.ReplicaSet); ok && !apiequality.Semantic.DeepEqual(o.Spec.Selector, rs.Spec.Selector) {
				errs = append(errs, field.Invalid(spec.Child("selector"), rs.Spec.Selector, "field is immutable"))
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Desired", Type: "integer", Description: "Replicas wanted."},
			{Name: "Current", Type: "integer", Description: "Replicas there are."},
			{Name: "Ready", Type: "integer", Description: "Replicas ready."},
		},
		cells: func(obj runtime.Object) []any {
			rs := obj.(*appsv1.ReplicaSet)
			return []any{*rs.Spec.Replicas, rs.Status.Replicas, rs.Status.ReadyReplicas}
		},
	}
}

func defaultReplicas(r **int32) {
	if *r == nil {
		one := int32(1)
		*r = &one
	}
}

func selectorString(sel *metav1.LabelSelector) string {
	s, err := metav1.LabelSelectorAsSelector(sel)
	if err != nil {
		return ""
	}
	return s.String()
}

// validateWorkload checks what Deployments and ReplicaSets share: the
// replicas, a selector that selects the template's labels, the template.
func validateWorkload(replicas *int32, sel *metav1.LabelSelector, tmpl *corev1.PodTemplateSpec, spec *field.Path) field.ErrorList {
	var errs field.ErrorList
	if replicas != nil && *replicas < 0 {
		errs = append(errs, field.Invalid(spec.Child("replicas"), *replicas, "must be greater than or equal to 0"))
	}
	return append(errs, validateTemplate(sel, tmpl, spec, corev1.RestartPolicyAlways)...)
}

// validateTemplate checks a workload's selector, that it selects its pod
// template, and the template, with one of policies.
func validateTemplate(sel *metav1.LabelSelector, tmpl *corev1.PodTemplateSpec, spec *field.Path, policies ...corev1.RestartPolicy) field.ErrorList {
	var errs field.ErrorList
	selPath := spec.Child("selector")
	switch s, err := metav1.LabelSelectorAsSelector(sel); {
	case sel == nil:
		errs = append(errs, field.Required(selPath, ""))
	case err != nil:
		errs = append(errs, field.Invalid(selPath, sel, err.Error()))
	case s.Empty():
		errs = append(errs, field.Invalid(selPath, sel, "empty selector is invalid for deployment"))
	case !s.Matches(labels.Set(tmpl.Labels)):
		errs = append(errs, field.Invalid(spec.Child("template", "metadata", "labels"), tmpl.Labels, "`selector` does not match template `labels`"))
	}
	tp := spec.Child("template", "spec")
	errs = append(errs, validatePodSpec(&tmpl.Spec, tp)...)
	if !slices.Contains(policies, tmpl.Spec.RestartPolicy) {
		errs = append(errs, field.NotSupported(tp.Child("restartPolicy"), tmpl.Spec.RestartPolicy, policies))
	}
	return errs
}

func validateStrategy(s *appsv1.DeploymentStrategy, path *field.Path) field.ErrorList {
	switch s.Type {
	case appsv1.RecreateDeploymentStrategyType:
		if s.RollingUpdate != nil {
			return field.ErrorList{field.Forbidden(path.Child("rollingUpdate"), "may not be specified when strategy `type` is 'Recreate'")}
		}
		return nil
	case appsv1.RollingUpdateDeploymentStrategyType:
	default:
		return field.ErrorList{field.NotSupported(path.Child("type"), s.Type, []appsv1.DeploymentStrategyType{appsv1.RecreateDeploymentStrategyType, appsv1.RollingUpdateDeploymentStrategyType})}
	}
	ru, rp := s.RollingUpdate, path.Child("rollingUpdate")
	var errs field.ErrorList
	// against 100 replicas: a percentage is then its own number
	surge, err1 := intstr.GetScaledValueFromIntOrPercent(ru.MaxSurge, 100, true)
	unavail, err2 := intstr.GetScaledValueFromIntOrPercent(ru.MaxUnavailable, 100, true)
	switch {
	case err1 != nil:
		errs = append(errs, field.Invalid(rp.Child("maxSurge"), ru.MaxSurge.String(), err1.Error()))
	case err2 != nil:
		errs = append(errs, field.Invalid(rp.Child("maxUnavailable"), ru.MaxUnavailable.String(), err2.Error()))
	case surge < 0 || unavail < 0:
		errs = append(errs, field.Invalid(rp, ru, "must be greater than or equal to 0"))
	case surge == 0 && unavail == 0:
		errs = append(errs, field.Invalid(rp.Child("maxUnavailable"), ru.MaxUnavailable.String(), "may not be 0 when `maxSurge` is 0"))
	case ru.MaxUnavailable.Type == intstr.String && unavail > 100:
		errs = append(errs, field.Invalid(rp.Child("maxUnavailable"), ru.MaxUnavailable.String(), "must not be greater than 100%"))
	}
	return errs
}
