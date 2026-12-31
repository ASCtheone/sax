package apiserver

import (
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// The core/v1 kinds sax k didn't serve yet: PodTemplates,
// ReplicationControllers (kept by the replicationcontroller controller),
// LimitRanges and ResourceQuotas (stored; neither is enforced yet).
func init() {
	register(podTemplates)
	register(replicationControllers)
	register(limitRanges)
	register(resourceQuotas)
}

func podTemplates() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("PodTemplate"),
		plural: "podtemplates", singular: "podtemplate", namespaced: true,
		newObj:    func() runtime.Object { return &corev1.PodTemplate{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   func(obj, _ runtime.Object) { defaultPodSpec(&obj.(*corev1.PodTemplate).Template.Spec) },
		validate: func(obj, _ runtime.Object) field.ErrorList {
			pt := obj.(*corev1.PodTemplate)
			return validatePodSpec(&pt.Template.Spec, field.NewPath("template", "spec"))
		},
		columns: templateColumns,
		cells: func(obj runtime.Object) []any {
			return templateCells(&obj.(*corev1.PodTemplate).Template)
		},
	}
}

// templateColumns are kubectl's for a pod template: its containers,
// their images, its labels.
var templateColumns = []metav1.TableColumnDefinition{
	{Name: "Containers", Type: "string", Description: "The template's containers."},
	{Name: "Images", Type: "string", Description: "Their images."},
	{Name: "Pod Labels", Type: "string", Description: "The template's labels."},
}

func templateCells(t *corev1.PodTemplateSpec) []any {
	var names, images []string
	for _, c := range t.Spec.Containers {
		names, images = append(names, c.Name), append(images, c.Image)
	}
	return []any{strings.Join(names, ","), strings.Join(images, ","), orNone(labels.FormatLabels(t.Labels))}
}

func replicationControllers() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("ReplicationController"),
		plural: "replicationcontrollers", singular: "replicationcontroller", namespaced: true,
		shortNames: []string{"rc"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &corev1.ReplicationController{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		scale: &scaler{
			get: func(obj runtime.Object) (int32, int32, string) {
				rc := obj.(*corev1.ReplicationController)
				return deref(rc.Spec.Replicas), rc.Status.Replicas, labels.SelectorFromSet(rc.Spec.Selector).String()
			},
			set: func(obj runtime.Object, n int32) { obj.(*corev1.ReplicationController).Spec.Replicas = &n },
		},
		prepare:  defaultReplicationController,
		validate: validateReplicationController,
		fields: func(obj runtime.Object) fields.Set {
			return fields.Set{"status.replicas": strconv.Itoa(int(obj.(*corev1.ReplicationController).Status.Replicas))}
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Desired", Type: "integer", Description: "Replicas wanted."},
			{Name: "Current", Type: "integer", Description: "Replicas there are."},
			{Name: "Ready", Type: "integer", Description: "Replicas ready."},
		},
		cells: func(obj runtime.Object) []any {
			rc := obj.(*corev1.ReplicationController)
			return []any{int64(deref(rc.Spec.Replicas)), int64(rc.Status.Replicas), int64(rc.Status.ReadyReplicas)}
		},
	}
}

// defaultReplicationController defaults as Kubernetes does: one replica,
// the template's labels as the selector and the controller's labels.
func defaultReplicationController(obj, _ runtime.Object) {
	rc := obj.(*corev1.ReplicationController)
	defaultReplicas(&rc.Spec.Replicas)
	if t := rc.Spec.Template; t != nil {
		if len(rc.Spec.Selector) == 0 {
			rc.Spec.Selector = t.Labels
		}
		if len(rc.Labels) == 0 {
			rc.Labels = t.Labels
		}
		defaultPodSpec(&t.Spec)
	}
}

func validateReplicationController(obj, _ runtime.Object) field.ErrorList {
	rc := obj.(*corev1.ReplicationController)
	if rc.Spec.Template == nil {
		return field.ErrorList{field.Required(specPath.Child("template"), "")}
	}
	return validateWorkload(rc.Spec.Replicas, &metav1.LabelSelector{MatchLabels: rc.Spec.Selector}, rc.Spec.Template, specPath)
}

var limitTypes = sets.New(corev1.LimitTypePod, corev1.LimitTypeContainer, corev1.LimitTypePersistentVolumeClaim)

func limitRanges() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("LimitRange"),
		plural: "limitranges", singular: "limitrange", namespaced: true, shortNames: []string{"limits"},
		newObj:    func() runtime.Object { return &corev1.LimitRange{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   defaultLimitRange,
		validate:  validateLimitRange,
		cells:     func(runtime.Object) []any { return []any{} },
	}
}

// defaultLimitRange defaults a container's default limits and requests
// as Kubernetes does: limits to max, requests to the default limits (or
// min).
func defaultLimitRange(obj, _ runtime.Object) {
	lr := obj.(*corev1.LimitRange)
	for i := range lr.Spec.Limits {
		l := &lr.Spec.Limits[i]
		if l.Type != corev1.LimitTypeContainer {
			continue
		}
		for k, v := range l.Max {
			if _, ok := l.Default[k]; !ok {
				if l.Default == nil {
					l.Default = corev1.ResourceList{}
				}
				l.Default[k] = v.DeepCopy()
			}
		}
		for k, v := range l.Default {
			if _, ok := l.DefaultRequest[k]; !ok {
				if l.DefaultRequest == nil {
					l.DefaultRequest = corev1.ResourceList{}
				}
				l.DefaultRequest[k] = v.DeepCopy()
			}
		}
		for k, v := range l.Min {
			if _, ok := l.DefaultRequest[k]; !ok {
				if l.DefaultRequest == nil {
					l.DefaultRequest = corev1.ResourceList{}
				}
				l.DefaultRequest[k] = v.DeepCopy()
			}
		}
	}
}

func validateLimitRange(obj, _ runtime.Object) field.ErrorList {
	var errs field.ErrorList
	seen := sets.New[corev1.LimitType]()
	for i, l := range obj.(*corev1.LimitRange).Spec.Limits {
		p := specPath.Child("limits").Index(i)
		if !limitTypes.Has(l.Type) {
			errs = append(errs, field.NotSupported(p.Child("type"), l.Type, sets.List(limitTypes)))
		}
		if seen.Has(l.Type) {
			errs = append(errs, field.Duplicate(p.Child("type"), l.Type))
		}
		seen.Insert(l.Type)
		for name, list := range map[string]corev1.ResourceList{"min": l.Min, "max": l.Max, "default": l.Default,
			"defaultRequest": l.DefaultRequest, "maxLimitRequestRatio": l.MaxLimitRequestRatio} {
			errs = append(errs, nonNegativeList(list, p.Child(name))...)
		}
		if l.Type == corev1.LimitTypePod && (len(l.Default) > 0 || len(l.DefaultRequest) > 0) {
			errs = append(errs, field.Forbidden(p.Child("default"), "may not be specified when `type` is 'Pod'"))
		}
		for k, min := range l.Min {
			if max, ok := l.Max[k]; ok && min.Cmp(max) > 0 {
				errs = append(errs, field.Invalid(p.Child("min").Key(string(k)), min.String(), "min value "+min.String()+" is greater than max value "+max.String()))
			}
		}
		for k, def := range l.DefaultRequest {
			if d, ok := l.Default[k]; ok && def.Cmp(d) > 0 {
				errs = append(errs, field.Invalid(p.Child("defaultRequest").Key(string(k)), def.String(), "default request value "+def.String()+" is greater than default limit value "+d.String()))
			}
		}
	}
	return errs
}

func nonNegativeList(list corev1.ResourceList, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	for k, q := range list {
		errs = append(errs, nonNegativeQuantity(&q, p.Key(string(k)))...)
	}
	return errs
}

var quotaScopes = sets.New(corev1.ResourceQuotaScopeTerminating, corev1.ResourceQuotaScopeNotTerminating,
	corev1.ResourceQuotaScopeBestEffort, corev1.ResourceQuotaScopeNotBestEffort, corev1.ResourceQuotaScopePriorityClass,
	corev1.ResourceQuotaScopeCrossNamespacePodAffinity, corev1.ResourceQuotaScopeVolumeAttributesClass)

func resourceQuotas() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("ResourceQuota"),
		plural: "resourcequotas", singular: "resourcequota", namespaced: true, shortNames: []string{"quota"},
		newObj:    func() runtime.Object { return &corev1.ResourceQuota{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true,
		prepare:   noPrepare,
		validate: func(obj, _ runtime.Object) field.ErrorList {
			q := obj.(*corev1.ResourceQuota)
			errs := nonNegativeList(q.Spec.Hard, specPath.Child("hard"))
			errs = append(errs, nonNegativeList(q.Status.Hard, field.NewPath("status", "hard"))...)
			errs = append(errs, nonNegativeList(q.Status.Used, field.NewPath("status", "used"))...)
			for i, s := range q.Spec.Scopes {
				if !quotaScopes.Has(s) {
					errs = append(errs, field.NotSupported(specPath.Child("scopes").Index(i), s, sets.List(quotaScopes)))
				}
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Request", Type: "string", Description: "Used and hard request quotas."},
			{Name: "Limit", Type: "string", Description: "Used and hard limit quotas."},
		},
		cells: func(obj runtime.Object) []any {
			q := obj.(*corev1.ResourceQuota)
			return []any{quotaUsage(q, false), quotaUsage(q, true)}
		},
	}
}

// quotaUsage is kubectl's Request or Limit column: "name: used/hard" for
// each quota of that sort, sorted.
func quotaUsage(q *corev1.ResourceQuota, limits bool) string {
	var parts []string
	for _, name := range sets.List(sets.KeySet(q.Spec.Hard)) {
		if strings.HasPrefix(string(name), "limits.") != limits {
			continue
		}
		used := q.Status.Used[name]
		hard := q.Spec.Hard[name]
		parts = append(parts, string(name)+": "+used.String()+"/"+hard.String())
	}
	return strings.Join(parts, ", ")
}
