package apiserver

import (
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func statefulSets() *resource {
	return &resource{
		gvk:    appsv1.SchemeGroupVersion.WithKind("StatefulSet"),
		plural: "statefulsets", singular: "statefulset", namespaced: true, shortNames: []string{"sts"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &appsv1.StatefulSet{} },
		validName: apivalidation.NameIsDNSLabel, // its pods are <name>-<ordinal>, a hostname
		status:    true, hasSpec: true,
		scale: &scaler{
			get: func(obj runtime.Object) (int32, int32, string) {
				s := obj.(*appsv1.StatefulSet)
				return *s.Spec.Replicas, s.Status.Replicas, selectorString(s.Spec.Selector)
			},
			set: func(obj runtime.Object, n int32) { obj.(*appsv1.StatefulSet).Spec.Replicas = &n },
		},
		prepare: func(obj, _ runtime.Object) { defaultStatefulSet(&obj.(*appsv1.StatefulSet).Spec) },
		validate: func(obj, old runtime.Object) field.ErrorList {
			s := obj.(*appsv1.StatefulSet)
			errs := validateStatefulSet(&s.Spec, field.NewPath("spec"))
			if o, ok := old.(*appsv1.StatefulSet); ok {
				errs = append(errs, validateStatefulSetUpdate(&s.Spec, &o.Spec)...)
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Ready", Type: "string", Description: "Ready replicas, of those wanted."},
		},
		cells: func(obj runtime.Object) []any {
			s := obj.(*appsv1.StatefulSet)
			return []any{fmt.Sprintf("%d/%d", s.Status.ReadyReplicas, *s.Spec.Replicas)}
		},
	}
}

func defaultStatefulSet(s *appsv1.StatefulSetSpec) {
	defaultReplicas(&s.Replicas)
	defaultPodSpec(&s.Template.Spec)
	if s.PodManagementPolicy == "" {
		s.PodManagementPolicy = appsv1.OrderedReadyPodManagement
	}
	u := &s.UpdateStrategy
	if u.Type == "" {
		u.Type = appsv1.RollingUpdateStatefulSetStrategyType
	}
	if u.Type == appsv1.RollingUpdateStatefulSetStrategyType {
		if u.RollingUpdate == nil {
			u.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{}
		}
		if u.RollingUpdate.Partition == nil {
			zero := int32(0)
			u.RollingUpdate.Partition = &zero
		}
	}
	if s.RevisionHistoryLimit == nil {
		n := int32(defaultRevisionHistory)
		s.RevisionHistoryLimit = &n
	}
	if s.PersistentVolumeClaimRetentionPolicy == nil {
		s.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
			WhenDeleted: appsv1.RetainPersistentVolumeClaimRetentionPolicyType, WhenScaled: appsv1.RetainPersistentVolumeClaimRetentionPolicyType}
	}
}

func validateStatefulSet(s *appsv1.StatefulSetSpec, spec *field.Path) field.ErrorList {
	errs := validateWorkload(s.Replicas, s.Selector, &s.Template, spec)
	if s.ServiceName != "" {
		for _, msg := range apivalidation.NameIsDNSLabel(s.ServiceName, false) {
			errs = append(errs, field.Invalid(spec.Child("serviceName"), s.ServiceName, msg))
		}
	}
	switch p := s.PodManagementPolicy; p {
	case appsv1.OrderedReadyPodManagement, appsv1.ParallelPodManagement:
	default:
		errs = append(errs, field.NotSupported(spec.Child("podManagementPolicy"), p,
			[]appsv1.PodManagementPolicyType{appsv1.OrderedReadyPodManagement, appsv1.ParallelPodManagement}))
	}
	u, up := s.UpdateStrategy, spec.Child("updateStrategy")
	switch u.Type {
	case appsv1.OnDeleteStatefulSetStrategyType:
		if u.RollingUpdate != nil {
			errs = append(errs, field.Forbidden(up.Child("rollingUpdate"), "only allowed for updateStrategy 'RollingUpdate'"))
		}
	case appsv1.RollingUpdateStatefulSetStrategyType:
		if p := u.RollingUpdate.Partition; p != nil && *p < 0 {
			errs = append(errs, field.Invalid(up.Child("rollingUpdate", "partition"), *p, "must be greater than or equal to 0"))
		}
		if u.RollingUpdate.MaxUnavailable != nil {
			errs = append(errs, field.Forbidden(up.Child("rollingUpdate", "maxUnavailable"), "not supported yet"))
		}
	default:
		errs = append(errs, field.NotSupported(up.Child("type"), u.Type,
			[]appsv1.StatefulSetUpdateStrategyType{appsv1.RollingUpdateStatefulSetStrategyType, appsv1.OnDeleteStatefulSetStrategyType}))
	}
	if s.MinReadySeconds < 0 {
		errs = append(errs, field.Invalid(spec.Child("minReadySeconds"), s.MinReadySeconds, "must be greater than or equal to 0"))
	}
	if s.Ordinals != nil && s.Ordinals.Start < 0 {
		errs = append(errs, field.Invalid(spec.Child("ordinals", "start"), s.Ordinals.Start, "must be greater than or equal to 0"))
	}
	for i := range s.VolumeClaimTemplates {
		t, tp := &s.VolumeClaimTemplates[i], spec.Child("volumeClaimTemplates").Index(i)
		for _, msg := range apivalidation.NameIsDNSLabel(t.Name, false) {
			errs = append(errs, field.Invalid(tp.Child("metadata", "name"), t.Name, msg))
		}
		errs = append(errs, ValidateClaimSpec(&t.Spec, tp.Child("spec"))...)
	}
	if rp := s.PersistentVolumeClaimRetentionPolicy; rp != nil {
		for name, v := range map[string]appsv1.PersistentVolumeClaimRetentionPolicyType{"whenDeleted": rp.WhenDeleted, "whenScaled": rp.WhenScaled} {
			if v != appsv1.RetainPersistentVolumeClaimRetentionPolicyType && v != appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
				errs = append(errs, field.NotSupported(spec.Child("persistentVolumeClaimRetentionPolicy", name), v,
					[]appsv1.PersistentVolumeClaimRetentionPolicyType{appsv1.RetainPersistentVolumeClaimRetentionPolicyType, appsv1.DeletePersistentVolumeClaimRetentionPolicyType}))
			}
		}
	}
	return errs
}

// validateStatefulSetUpdate: Kubernetes lets an update change replicas,
// ordinals, the template, the update strategy, the revision history
// limit, the claims' retention policy and minReadySeconds only.
func validateStatefulSetUpdate(s, old *appsv1.StatefulSetSpec) field.ErrorList {
	a, b := s.DeepCopy(), old.DeepCopy()
	for _, x := range []*appsv1.StatefulSetSpec{a, b} {
		x.Replicas, x.Ordinals, x.Template, x.UpdateStrategy = nil, nil, corev1.PodTemplateSpec{}, appsv1.StatefulSetUpdateStrategy{}
		x.RevisionHistoryLimit, x.PersistentVolumeClaimRetentionPolicy, x.MinReadySeconds = nil, nil, 0
	}
	if !apiequality.Semantic.DeepEqual(a, b) {
		return field.ErrorList{field.Forbidden(field.NewPath("spec"), "updates to statefulset spec for fields other than 'replicas', 'ordinals', "+
			"'template', 'updateStrategy', 'revisionHistoryLimit', 'persistentVolumeClaimRetentionPolicy' and 'minReadySeconds' are forbidden")}
	}
	return nil
}
