package apiserver

import (
	"encoding/json"
	"reflect"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// autoscaling/v1 has only a CPU target: what else a v2 autoscaler has
// goes in these annotations of its v1 form, as Kubernetes does, so that a
// v1 client's update keeps it. Their values here are v2's JSON.
const (
	hpaMetricsAnnotation        = "autoscaling.alpha.kubernetes.io/metrics"
	hpaCurrentMetricsAnnotation = "autoscaling.alpha.kubernetes.io/current-metrics"
	hpaConditionsAnnotation     = "autoscaling.alpha.kubernetes.io/conditions"
	hpaBehaviorAnnotation       = "autoscaling.alpha.kubernetes.io/behavior"
)

func init() {
	storageConverters[reflect.TypeOf(&autoscalingv1.HorizontalPodAutoscaler{})] = func(obj runtime.Object) runtime.Object {
		return hpaToV2(obj.(*autoscalingv1.HorizontalPodAutoscaler))
	}
}

func hpaV1() *resource {
	return &resource{
		gvk:    autoscalingv1.SchemeGroupVersion.WithKind("HorizontalPodAutoscaler"),
		plural: "horizontalpodautoscalers", singular: "horizontalpodautoscaler", namespaced: true, shortNames: []string{"hpa"},
		newObj:    func() runtime.Object { return &autoscalingv1.HorizontalPodAutoscaler{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		fromStorage: func(data []byte) (runtime.Object, error) {
			var h autoscalingv2.HorizontalPodAutoscaler
			if err := json.Unmarshal(data, &h); err != nil {
				return nil, err
			}
			return hpaToV1(&h), nil
		},
		// v1 gets v2's defaults and checks, through v2
		prepare: func(obj, _ runtime.Object) {
			h := obj.(*autoscalingv1.HorizontalPodAutoscaler)
			v2 := hpaToV2(h)
			defaultHPA(v2)
			*h = *hpaToV1(v2)
		},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateHPA(hpaToV2(obj.(*autoscalingv1.HorizontalPodAutoscaler)))
		},
		columns: hpaColumns,
		cells: func(obj runtime.Object) []any {
			return hpaCells(hpaToV2(obj.(*autoscalingv1.HorizontalPodAutoscaler)))
		},
	}
}

// isCPUUtilization is whether m is a CPU utilization target.
func isCPUUtilization(m autoscalingv2.MetricSpec) bool {
	return m.Type == autoscalingv2.ResourceMetricSourceType && m.Resource != nil && m.Resource.Name == corev1.ResourceCPU &&
		m.Resource.Target.Type == autoscalingv2.UtilizationMetricType && m.Resource.Target.AverageUtilization != nil
}

// hpaToV1 is h in autoscaling/v1: the first CPU utilization target is
// v1's, the rest goes in annotations.
func hpaToV1(h *autoscalingv2.HorizontalPodAutoscaler) *autoscalingv1.HorizontalPodAutoscaler {
	out := &autoscalingv1.HorizontalPodAutoscaler{ObjectMeta: *h.ObjectMeta.DeepCopy()}
	out.SetGroupVersionKind(autoscalingv1.SchemeGroupVersion.WithKind("HorizontalPodAutoscaler"))
	out.Spec = autoscalingv1.HorizontalPodAutoscalerSpec{ScaleTargetRef: autoscalingv1.CrossVersionObjectReference(h.Spec.ScaleTargetRef),
		MinReplicas: copyPtr(h.Spec.MinReplicas), MaxReplicas: h.Spec.MaxReplicas}
	var metrics []autoscalingv2.MetricSpec
	for _, m := range h.Spec.Metrics {
		if out.Spec.TargetCPUUtilizationPercentage == nil && isCPUUtilization(m) {
			out.Spec.TargetCPUUtilizationPercentage = copyPtr(m.Resource.Target.AverageUtilization)
			continue
		}
		metrics = append(metrics, *m.DeepCopy())
	}
	st := h.Status
	out.Status = autoscalingv1.HorizontalPodAutoscalerStatus{ObservedGeneration: copyPtr(st.ObservedGeneration),
		LastScaleTime: st.LastScaleTime.DeepCopy(), CurrentReplicas: st.CurrentReplicas, DesiredReplicas: st.DesiredReplicas}
	var current []autoscalingv2.MetricStatus
	for _, m := range st.CurrentMetrics {
		if out.Status.CurrentCPUUtilizationPercentage == nil && m.Type == autoscalingv2.ResourceMetricSourceType && m.Resource != nil &&
			m.Resource.Name == corev1.ResourceCPU && m.Resource.Current.AverageUtilization != nil {
			out.Status.CurrentCPUUtilizationPercentage = copyPtr(m.Resource.Current.AverageUtilization)
			continue
		}
		current = append(current, *m.DeepCopy())
	}
	setAnnotation(&out.ObjectMeta.Annotations, hpaMetricsAnnotation, metrics, len(metrics) > 0)
	setAnnotation(&out.ObjectMeta.Annotations, hpaCurrentMetricsAnnotation, current, len(current) > 0)
	setAnnotation(&out.ObjectMeta.Annotations, hpaConditionsAnnotation, st.Conditions, len(st.Conditions) > 0)
	setAnnotation(&out.ObjectMeta.Annotations, hpaBehaviorAnnotation, h.Spec.Behavior, h.Spec.Behavior != nil)
	return out
}

// hpaToV2 is h in autoscaling/v2, with what its annotations carry.
func hpaToV2(h *autoscalingv1.HorizontalPodAutoscaler) *autoscalingv2.HorizontalPodAutoscaler {
	out := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: *h.ObjectMeta.DeepCopy()}
	out.SetGroupVersionKind(autoscalingv2.SchemeGroupVersion.WithKind("HorizontalPodAutoscaler"))
	ann := out.Annotations
	out.Spec = autoscalingv2.HorizontalPodAutoscalerSpec{ScaleTargetRef: autoscalingv2.CrossVersionObjectReference(h.Spec.ScaleTargetRef),
		MinReplicas: copyPtr(h.Spec.MinReplicas), MaxReplicas: h.Spec.MaxReplicas}
	// the CPU target goes last, as Kubernetes puts it
	out.Spec.Metrics = fromAnnotation[[]autoscalingv2.MetricSpec](ann, hpaMetricsAnnotation)
	if p := h.Spec.TargetCPUUtilizationPercentage; p != nil {
		out.Spec.Metrics = append(out.Spec.Metrics, cpuUtilization(*p))
	}
	if b := fromAnnotation[*autoscalingv2.HorizontalPodAutoscalerBehavior](ann, hpaBehaviorAnnotation); b != nil {
		out.Spec.Behavior = b
	}
	st := h.Status
	out.Status = autoscalingv2.HorizontalPodAutoscalerStatus{ObservedGeneration: copyPtr(st.ObservedGeneration),
		LastScaleTime: st.LastScaleTime.DeepCopy(), CurrentReplicas: st.CurrentReplicas, DesiredReplicas: st.DesiredReplicas,
		Conditions:     fromAnnotation[[]autoscalingv2.HorizontalPodAutoscalerCondition](ann, hpaConditionsAnnotation),
		CurrentMetrics: fromAnnotation[[]autoscalingv2.MetricStatus](ann, hpaCurrentMetricsAnnotation)}
	if p := st.CurrentCPUUtilizationPercentage; p != nil {
		out.Status.CurrentMetrics = append(out.Status.CurrentMetrics, autoscalingv2.MetricStatus{Type: autoscalingv2.ResourceMetricSourceType,
			Resource: &autoscalingv2.ResourceMetricStatus{Name: corev1.ResourceCPU, Current: autoscalingv2.MetricValueStatus{AverageUtilization: copyPtr(p)}}})
	}
	for _, k := range []string{hpaMetricsAnnotation, hpaCurrentMetricsAnnotation, hpaConditionsAnnotation, hpaBehaviorAnnotation} {
		delete(ann, k)
	}
	if len(ann) == 0 {
		out.Annotations = nil
	}
	return out
}

// setAnnotation sets key to v's JSON if set, else removes it.
func setAnnotation(ann *map[string]string, key string, v any, set bool) {
	if !set {
		delete(*ann, key)
		return
	}
	if *ann == nil {
		*ann = map[string]string{}
	}
	(*ann)[key] = string(mustJSON(v))
}

// fromAnnotation is key's JSON value; zero if there is none, or it is
// not T's (a client wrote it).
func fromAnnotation[T any](ann map[string]string, key string) T {
	var v T
	if s, ok := ann[key]; ok {
		if json.Unmarshal([]byte(s), &v) != nil {
			var zero T
			return zero
		}
	}
	return v
}

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
