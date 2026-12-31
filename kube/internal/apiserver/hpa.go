package apiserver

import (
	"fmt"
	"strconv"
	"strings"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// HorizontalPodAutoscalers, stored as autoscaling/v2; v1 is served by
// conversion (hpaconvert.go). v2 registers first: the preferred version.
func init() {
	register(hpaV2)
	register(hpaV1)
}

// defaultCPUUtilization is an autoscaler's target without metrics, as
// Kubernetes defaults it.
const defaultCPUUtilization = 80

func hpaV2() *resource {
	return &resource{
		gvk:    autoscalingv2.SchemeGroupVersion.WithKind("HorizontalPodAutoscaler"),
		plural: "horizontalpodautoscalers", singular: "horizontalpodautoscaler", namespaced: true,
		shortNames: []string{"hpa"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &autoscalingv2.HorizontalPodAutoscaler{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) { defaultHPA(obj.(*autoscalingv2.HorizontalPodAutoscaler)) },
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateHPA(obj.(*autoscalingv2.HorizontalPodAutoscaler))
		},
		columns: hpaColumns,
		cells:   func(obj runtime.Object) []any { return hpaCells(obj.(*autoscalingv2.HorizontalPodAutoscaler)) },
	}
}

var hpaColumns = []metav1.TableColumnDefinition{
	{Name: "Reference", Type: "string", Description: "What it scales."},
	{Name: "Targets", Type: "string", Description: "Its metrics' current values and targets."},
	{Name: "MinPods", Type: "string", Description: "The fewest replicas it scales to."},
	{Name: "MaxPods", Type: "integer", Description: "The most replicas it scales to."},
	{Name: "Replicas", Type: "integer", Description: "The target's replicas, when last seen."},
}

// defaultHPA sets Kubernetes' defaults: one replica at least, CPU at 80%
// of the requests, and a behavior's missing rules.
func defaultHPA(h *autoscalingv2.HorizontalPodAutoscaler) {
	if h.Spec.MinReplicas == nil {
		h.Spec.MinReplicas = ptrTo(int32(1))
	}
	if len(h.Spec.Metrics) == 0 {
		h.Spec.Metrics = []autoscalingv2.MetricSpec{cpuUtilization(defaultCPUUtilization)}
	}
	if b := h.Spec.Behavior; b != nil {
		b.ScaleUp = scalingRules(b.ScaleUp, defaultScaleUp())
		b.ScaleDown = scalingRules(b.ScaleDown, defaultScaleDown())
	}
}

func cpuUtilization(percent int32) autoscalingv2.MetricSpec {
	return autoscalingv2.MetricSpec{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
		Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: ptrTo(percent)}}}
}

// defaultScaleUp is Kubernetes' scale-up rules: at once, by 4 pods or
// double, whichever is more, every 15 seconds.
func defaultScaleUp() *autoscalingv2.HPAScalingRules {
	return &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptrTo(int32(0)), SelectPolicy: ptrTo(autoscalingv2.MaxChangePolicySelect),
		Policies: []autoscalingv2.HPAScalingPolicy{{Type: autoscalingv2.PodsScalingPolicy, Value: 4, PeriodSeconds: 15}, {Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15}}}
}

// defaultScaleDown is Kubernetes' scale-down rules: down to the target
// every 15 seconds; the stabilization window is the controller's (300s).
func defaultScaleDown() *autoscalingv2.HPAScalingRules {
	return &autoscalingv2.HPAScalingRules{SelectPolicy: ptrTo(autoscalingv2.MaxChangePolicySelect),
		Policies: []autoscalingv2.HPAScalingPolicy{{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15}}}
}

// scalingRules is r with def's values where r has none.
func scalingRules(r, def *autoscalingv2.HPAScalingRules) *autoscalingv2.HPAScalingRules {
	if r == nil {
		return def
	}
	if r.StabilizationWindowSeconds == nil {
		r.StabilizationWindowSeconds = def.StabilizationWindowSeconds
	}
	if r.SelectPolicy == nil {
		r.SelectPolicy = def.SelectPolicy
	}
	if len(r.Policies) == 0 {
		r.Policies = def.Policies
	}
	return r
}

func ptrTo[T any](v T) *T { return &v }

// validateHPA checks what Kubernetes does of an autoscaler's spec.
func validateHPA(h *autoscalingv2.HorizontalPodAutoscaler) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	ref := h.Spec.ScaleTargetRef
	if ref.Kind == "" {
		errs = append(errs, field.Required(spec.Child("scaleTargetRef", "kind"), ""))
	}
	if ref.Name == "" {
		errs = append(errs, field.Required(spec.Child("scaleTargetRef", "name"), ""))
	} else if strings.ContainsAny(ref.Name, "/%") {
		errs = append(errs, field.Invalid(spec.Child("scaleTargetRef", "name"), ref.Name, "may not contain '/' or '%'"))
	}
	if h.Spec.MinReplicas != nil && *h.Spec.MinReplicas < 1 {
		errs = append(errs, field.Invalid(spec.Child("minReplicas"), *h.Spec.MinReplicas, "must be greater than or equal to 1"))
	}
	if h.Spec.MaxReplicas < 1 {
		errs = append(errs, field.Invalid(spec.Child("maxReplicas"), h.Spec.MaxReplicas, "must be greater than 0"))
	}
	if h.Spec.MinReplicas != nil && h.Spec.MaxReplicas < *h.Spec.MinReplicas {
		errs = append(errs, field.Invalid(spec.Child("maxReplicas"), h.Spec.MaxReplicas, "must be greater than or equal to `minReplicas`"))
	}
	for i, m := range h.Spec.Metrics {
		errs = append(errs, validateMetric(m, spec.Child("metrics").Index(i))...)
	}
	if b := h.Spec.Behavior; b != nil {
		errs = append(errs, validateScalingRules(b.ScaleUp, spec.Child("behavior", "scaleUp"))...)
		errs = append(errs, validateScalingRules(b.ScaleDown, spec.Child("behavior", "scaleDown"))...)
	}
	return errs
}

var metricTypes = []autoscalingv2.MetricSourceType{autoscalingv2.ObjectMetricSourceType, autoscalingv2.PodsMetricSourceType,
	autoscalingv2.ResourceMetricSourceType, autoscalingv2.ContainerResourceMetricSourceType, autoscalingv2.ExternalMetricSourceType}

func validateMetric(m autoscalingv2.MetricSpec, p *field.Path) field.ErrorList {
	switch m.Type {
	case autoscalingv2.ResourceMetricSourceType:
		if m.Resource == nil {
			return field.ErrorList{field.Required(p.Child("resource"), "must populate information for the given metric source")}
		}
		return validateResourceTarget(m.Resource.Name, m.Resource.Target, p.Child("resource"))
	case autoscalingv2.ContainerResourceMetricSourceType:
		if m.ContainerResource == nil {
			return field.ErrorList{field.Required(p.Child("containerResource"), "must populate information for the given metric source")}
		}
		errs := validateResourceTarget(m.ContainerResource.Name, m.ContainerResource.Target, p.Child("containerResource"))
		if m.ContainerResource.Container == "" {
			errs = append(errs, field.Required(p.Child("containerResource", "container"), "must specify a container"))
		}
		return errs
	case autoscalingv2.ObjectMetricSourceType, autoscalingv2.PodsMetricSourceType, autoscalingv2.ExternalMetricSourceType:
		return nil // checked by the controller, which serves none of them yet
	case "":
		return field.ErrorList{field.Required(p.Child("type"), "must specify a metric source type")}
	}
	return field.ErrorList{field.NotSupported(p.Child("type"), m.Type, metricTypes)}
}

func validateResourceTarget(name corev1.ResourceName, t autoscalingv2.MetricTarget, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if name == "" {
		errs = append(errs, field.Required(p.Child("name"), "must specify a resource name"))
	}
	tp := p.Child("target")
	switch t.Type {
	case autoscalingv2.UtilizationMetricType:
		if t.AverageUtilization == nil || *t.AverageUtilization <= 0 {
			errs = append(errs, field.Required(tp.Child("averageUtilization"), "must be greater than 0"))
		}
	case autoscalingv2.AverageValueMetricType:
		if t.AverageValue == nil || t.AverageValue.Sign() <= 0 {
			errs = append(errs, field.Required(tp.Child("averageValue"), "must be positive"))
		}
	default:
		errs = append(errs, field.NotSupported(tp.Child("type"), t.Type,
			[]autoscalingv2.MetricTargetType{autoscalingv2.UtilizationMetricType, autoscalingv2.AverageValueMetricType}))
	}
	return errs
}

// Kubernetes' bounds on scaling rules.
const (
	maxStabilizationWindow = 3600
	maxPolicyPeriod        = 1800
)

func validateScalingRules(r *autoscalingv2.HPAScalingRules, p *field.Path) field.ErrorList {
	if r == nil {
		return nil
	}
	var errs field.ErrorList
	if w := r.StabilizationWindowSeconds; w != nil && (*w < 0 || *w > maxStabilizationWindow) {
		errs = append(errs, field.Invalid(p.Child("stabilizationWindowSeconds"), *w, fmt.Sprintf("must be between 0 and %d", maxStabilizationWindow)))
	}
	if sp := r.SelectPolicy; sp != nil && *sp != autoscalingv2.MaxChangePolicySelect && *sp != autoscalingv2.MinChangePolicySelect && *sp != autoscalingv2.DisabledPolicySelect {
		errs = append(errs, field.NotSupported(p.Child("selectPolicy"), *sp, []autoscalingv2.ScalingPolicySelect{
			autoscalingv2.MaxChangePolicySelect, autoscalingv2.MinChangePolicySelect, autoscalingv2.DisabledPolicySelect}))
	}
	for i, pol := range r.Policies {
		pp := p.Child("policies").Index(i)
		if pol.Type != autoscalingv2.PodsScalingPolicy && pol.Type != autoscalingv2.PercentScalingPolicy {
			errs = append(errs, field.NotSupported(pp.Child("type"), pol.Type, []autoscalingv2.HPAScalingPolicyType{autoscalingv2.PodsScalingPolicy, autoscalingv2.PercentScalingPolicy}))
		}
		if pol.Value <= 0 {
			errs = append(errs, field.Invalid(pp.Child("value"), pol.Value, "must be greater than zero"))
		}
		if pol.PeriodSeconds <= 0 || pol.PeriodSeconds > maxPolicyPeriod {
			errs = append(errs, field.Invalid(pp.Child("periodSeconds"), pol.PeriodSeconds, fmt.Sprintf("must be between 1 and %d", maxPolicyPeriod)))
		}
	}
	return errs
}

func hpaCells(h *autoscalingv2.HorizontalPodAutoscaler) []any {
	minPods := "<unset>"
	if h.Spec.MinReplicas != nil {
		minPods = strconv.Itoa(int(*h.Spec.MinReplicas))
	}
	ref := h.Spec.ScaleTargetRef.Kind + "/" + h.Spec.ScaleTargetRef.Name
	return []any{ref, hpaTargets(h.Spec.Metrics, h.Status.CurrentMetrics), minPods, int64(h.Spec.MaxReplicas), int64(h.Status.CurrentReplicas)}
}

// hpaTargets is kubectl's TARGETS: each metric's current value (from the
// status, at the same index) and its target, the first two of them.
func hpaTargets(specs []autoscalingv2.MetricSpec, statuses []autoscalingv2.MetricStatus) string {
	if len(specs) == 0 {
		return "<none>"
	}
	var list []string
	for i, spec := range specs {
		var st *autoscalingv2.MetricStatus
		if i < len(statuses) {
			st = &statuses[i]
		}
		list = append(list, metricTarget(spec, st))
	}
	if len(list) > 2 {
		return strings.Join(list[:2], ", ") + fmt.Sprintf(" + %d more...", len(list)-2)
	}
	return strings.Join(list, ", ")
}

func metricTarget(spec autoscalingv2.MetricSpec, st *autoscalingv2.MetricStatus) string {
	var name corev1.ResourceName
	var target autoscalingv2.MetricTarget
	var current *autoscalingv2.MetricValueStatus
	switch {
	case spec.Resource != nil:
		name, target = spec.Resource.Name, spec.Resource.Target
		if st != nil && st.Resource != nil {
			current = &st.Resource.Current
		}
	case spec.ContainerResource != nil:
		name, target = spec.ContainerResource.Name, spec.ContainerResource.Target
		if st != nil && st.ContainerResource != nil {
			current = &st.ContainerResource.Current
		}
	default:
		return "<unknown type>"
	}
	cur := "<unknown>"
	if target.AverageValue != nil {
		if current != nil && current.AverageValue != nil {
			cur = current.AverageValue.String()
		}
		return fmt.Sprintf("%s: %s/%s", name, cur, target.AverageValue.String())
	}
	if current != nil && current.AverageUtilization != nil {
		cur = fmt.Sprintf("%d%%", *current.AverageUtilization)
	}
	want := "<auto>"
	if target.AverageUtilization != nil {
		want = fmt.Sprintf("%d%%", *target.AverageUtilization)
	}
	return fmt.Sprintf("%s: %s/%s", name, cur, want)
}
