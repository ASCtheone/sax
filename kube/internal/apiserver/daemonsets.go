package apiserver

import (
	"bytes"
	"fmt"
	"strings"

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

func daemonSets() *resource {
	return &resource{
		gvk:    appsv1.SchemeGroupVersion.WithKind("DaemonSet"),
		plural: "daemonsets", singular: "daemonset", namespaced: true, shortNames: []string{"ds"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &appsv1.DaemonSet{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) {
			ds := obj.(*appsv1.DaemonSet)
			defaultPodSpec(&ds.Spec.Template.Spec)
			s := &ds.Spec.UpdateStrategy
			if s.Type == "" {
				s.Type = appsv1.RollingUpdateDaemonSetStrategyType
			}
			if s.Type == appsv1.RollingUpdateDaemonSetStrategyType {
				if s.RollingUpdate == nil {
					s.RollingUpdate = &appsv1.RollingUpdateDaemonSet{}
				}
				if s.RollingUpdate.MaxUnavailable == nil {
					one := intstr.FromInt32(1)
					s.RollingUpdate.MaxUnavailable = &one
				}
				if s.RollingUpdate.MaxSurge == nil {
					zero := intstr.FromInt32(0)
					s.RollingUpdate.MaxSurge = &zero
				}
			}
			if ds.Spec.RevisionHistoryLimit == nil {
				n := int32(defaultRevisionHistory)
				ds.Spec.RevisionHistoryLimit = &n
			}
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			ds := obj.(*appsv1.DaemonSet)
			spec := field.NewPath("spec")
			errs := validateTemplate(ds.Spec.Selector, &ds.Spec.Template, spec, corev1.RestartPolicyAlways)
			if ds.Spec.MinReadySeconds < 0 {
				errs = append(errs, field.Invalid(spec.Child("minReadySeconds"), ds.Spec.MinReadySeconds, "must be greater than or equal to 0"))
			}
			errs = append(errs, validateDaemonStrategy(&ds.Spec.UpdateStrategy, spec.Child("updateStrategy"))...)
			if o, ok := old.(*appsv1.DaemonSet); ok && !apiequality.Semantic.DeepEqual(o.Spec.Selector, ds.Spec.Selector) {
				errs = append(errs, field.Invalid(spec.Child("selector"), ds.Spec.Selector, "field is immutable"))
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Desired", Type: "integer", Description: "Nodes that should run the pod."},
			{Name: "Current", Type: "integer", Description: "Nodes that run it."},
			{Name: "Ready", Type: "integer", Description: "Nodes where it is ready."},
			{Name: "Up-to-date", Type: "integer", Description: "Nodes that run the current template."},
			{Name: "Available", Type: "integer", Description: "Nodes where it is available."},
			{Name: "Node Selector", Type: "string", Description: "The template's node selector."},
		},
		cells: func(obj runtime.Object) []any {
			ds := obj.(*appsv1.DaemonSet)
			st := ds.Status
			sel := labels.SelectorFromSet(ds.Spec.Template.Spec.NodeSelector).String()
			if sel == "" {
				sel = "<none>"
			}
			return []any{st.DesiredNumberScheduled, st.CurrentNumberScheduled, st.NumberReady, st.UpdatedNumberScheduled, st.NumberAvailable, sel}
		},
	}
}

func validateDaemonStrategy(s *appsv1.DaemonSetUpdateStrategy, path *field.Path) field.ErrorList {
	switch s.Type {
	case appsv1.OnDeleteDaemonSetStrategyType:
		if s.RollingUpdate != nil {
			return field.ErrorList{field.Forbidden(path.Child("rollingUpdate"), "may not be specified when strategy `type` is 'OnDelete'")}
		}
		return nil
	case appsv1.RollingUpdateDaemonSetStrategyType:
	default:
		return field.ErrorList{field.NotSupported(path.Child("type"), s.Type,
			[]appsv1.DaemonSetUpdateStrategyType{appsv1.OnDeleteDaemonSetStrategyType, appsv1.RollingUpdateDaemonSetStrategyType})}
	}
	ru, rp := s.RollingUpdate, path.Child("rollingUpdate")
	surge, err1 := intstr.GetScaledValueFromIntOrPercent(ru.MaxSurge, 100, true)
	unavail, err2 := intstr.GetScaledValueFromIntOrPercent(ru.MaxUnavailable, 100, true)
	switch {
	case err1 != nil:
		return field.ErrorList{field.Invalid(rp.Child("maxSurge"), ru.MaxSurge.String(), err1.Error())}
	case err2 != nil:
		return field.ErrorList{field.Invalid(rp.Child("maxUnavailable"), ru.MaxUnavailable.String(), err2.Error())}
	case surge < 0 || unavail < 0:
		return field.ErrorList{field.Invalid(rp, ru, "must be greater than or equal to 0")}
	case surge == 0 && unavail == 0:
		return field.ErrorList{field.Invalid(rp.Child("maxUnavailable"), ru.MaxUnavailable.String(), "may not be 0 when `maxSurge` is 0")}
	case surge > 0 && unavail > 0:
		return field.ErrorList{field.Invalid(rp.Child("maxSurge"), ru.MaxSurge.String(), "may not be set when maxUnavailable is non-zero")}
	case ru.MaxUnavailable.Type == intstr.String && unavail > 100, ru.MaxSurge.Type == intstr.String && surge > 100:
		return field.ErrorList{field.Invalid(rp, ru, "must not be greater than 100%")}
	}
	return nil
}

// controllerRevisions are the template history of DaemonSets (and later
// StatefulSets), which kubectl rollout history and undo read.
func controllerRevisions() *resource {
	return &resource{
		gvk:    appsv1.SchemeGroupVersion.WithKind("ControllerRevision"),
		plural: "controllerrevisions", singular: "controllerrevision", namespaced: true,
		newObj:    func() runtime.Object { return &appsv1.ControllerRevision{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   func(runtime.Object, runtime.Object) {},
		validate: func(obj, old runtime.Object) field.ErrorList {
			cr := obj.(*appsv1.ControllerRevision)
			var errs field.ErrorList
			if cr.Revision < 0 {
				errs = append(errs, field.Invalid(field.NewPath("revision"), cr.Revision, "must be greater than or equal to 0"))
			}
			if o, ok := old.(*appsv1.ControllerRevision); ok && !bytes.Equal(o.Data.Raw, cr.Data.Raw) {
				errs = append(errs, field.Invalid(field.NewPath("data"), "", "field is immutable"))
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Controller", Type: "string", Description: "Its owner."},
			{Name: "Revision", Type: "integer", Description: "Its revision."},
		},
		cells: func(obj runtime.Object) []any {
			cr := obj.(*appsv1.ControllerRevision)
			owner := "<none>"
			if ref := metav1.GetControllerOfNoCopy(cr); ref != nil {
				group, _, _ := strings.Cut(ref.APIVersion, "/")
				if !strings.Contains(ref.APIVersion, "/") {
					group = ""
				}
				owner = strings.ToLower(ref.Kind)
				if group != "" {
					owner += "." + group
				}
				owner = fmt.Sprintf("%s/%s", owner, ref.Name)
			}
			return []any{owner, cr.Revision}
		},
	}
}
