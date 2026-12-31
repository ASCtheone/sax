package controller

import (
	"context"
	"fmt"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	autoscalinglisters "k8s.io/client-go/listers/autoscaling/v2"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// hpaSyncPeriod is how often each autoscaler looks at its metrics
// (Kubernetes' --horizontal-pod-autoscaler-sync-period).
const hpaSyncPeriod = 15 * time.Second

func init() {
	register(starter{name: "horizontalpodautoscalers", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		m, err := newMetricsAPI(client)
		if err != nil {
			return nil, err
		}
		c, err := newHPAs(client, f, m, o.Now, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// hpas is Kubernetes' horizontal pod autoscaler: every sync period each
// autoscaler reads its target's scale and its pods' usage, and sets the
// replicas its metrics ask for, within its bounds and behavior.
type hpas struct {
	client  kubernetes.Interface
	hpas    autoscalinglisters.HorizontalPodAutoscalerLister
	pods    corelisters.PodLister
	metrics podMetricsSource
	history *hpaHistory
	now     func() time.Time
	period  time.Duration
	*loop
}

func newHPAs(client kubernetes.Interface, f informers.SharedInformerFactory, m podMetricsSource, now func() time.Time, logf Logf) (*hpas, error) {
	c := &hpas{client: client, hpas: f.Autoscaling().V2().HorizontalPodAutoscalers().Lister(), pods: f.Core().V1().Pods().Lister(),
		metrics: m, history: newHPAHistory(), now: now, period: hpaSyncPeriod}
	c.loop = newLoop("horizontalpodautoscalers", logf, c.sync)
	// a status write is no news: the sync period brings the next look
	_, err := f.Autoscaling().V2().HorizontalPodAutoscalers().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: c.add,
		UpdateFunc: func(old, obj any) {
			if object(old) == nil || object(obj) == nil || object(old).GetGeneration() != object(obj).GetGeneration() {
				c.add(obj)
			}
		},
		DeleteFunc: c.add,
	})
	return c, err
}

func (c *hpas) sync(ctx context.Context, key string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		return nil
	}
	cur, err := c.hpas.HorizontalPodAutoscalers(ns).Get(name)
	if apierrors.IsNotFound(err) {
		c.history.forget(key)
		return nil
	} else if err != nil {
		return err
	}
	hpa := cur.DeepCopy()
	err = c.reconcile(ctx, key, hpa)
	if uerr := c.writeStatus(ctx, cur, hpa); uerr != nil && err == nil {
		err = uerr
	}
	c.q.AddAfter(key, c.period)
	if err != nil {
		c.logf("horizontalpodautoscaler %s: %v", key, err)
	}
	return nil // the sync period retries
}

// reconcile sets hpa's target's replicas and hpa's status.
func (c *hpas) reconcile(ctx context.Context, key string, hpa *autoscalingv2.HorizontalPodAutoscaler) error {
	scale, err := c.getScale(ctx, hpa)
	if err != nil {
		c.condition(hpa, autoscalingv2.AbleToScale, corev1.ConditionFalse, "FailedGetScale", "the HPA controller was unable to get the target's current scale: %v", err)
		return err
	}
	c.condition(hpa, autoscalingv2.AbleToScale, corev1.ConditionTrue, "SucceededGetScale", "the HPA controller was able to get the target's current scale")
	current, minReplicas := scale.Spec.Replicas, int32(1)
	if hpa.Spec.MinReplicas != nil {
		minReplicas = *hpa.Spec.MinReplicas
	}
	desired, rescale := current, true
	var statuses []autoscalingv2.MetricStatus
	switch {
	case current == 0 && minReplicas != 0:
		desired, rescale = 0, false
		c.condition(hpa, autoscalingv2.ScalingActive, corev1.ConditionFalse, "ScalingDisabled", "scaling is disabled since the replica count of the target is zero")
	case current > hpa.Spec.MaxReplicas:
		desired = hpa.Spec.MaxReplicas
	case current < minReplicas:
		desired = minReplicas
	default:
		proposed, st, err := c.replicasForMetrics(ctx, hpa, scale)
		if err != nil {
			c.setStatus(hpa, current, hpa.Status.DesiredReplicas, st, false)
			return err
		}
		statuses = st
		desired = c.normalize(key, hpa, current, proposed, minReplicas)
		rescale = desired != current
	}
	if rescale {
		if err := c.rescale(ctx, key, hpa, scale, desired); err != nil {
			c.setStatus(hpa, current, hpa.Status.DesiredReplicas, statuses, false)
			return err
		}
	}
	c.setStatus(hpa, current, desired, statuses, rescale)
	return nil
}

// normalize applies hpa's behavior, with its conditions.
func (c *hpas) normalize(key string, hpa *autoscalingv2.HorizontalPodAutoscaler, current, proposed, minReplicas int32) int32 {
	n := c.history.normalize(key, hpa, current, proposed, minReplicas, c.now())
	if n.stabilized {
		c.condition(hpa, autoscalingv2.AbleToScale, corev1.ConditionTrue, n.stableReason, "%s", n.stableMessage)
	} else {
		c.condition(hpa, autoscalingv2.AbleToScale, corev1.ConditionTrue, "ReadyForNewScale", "recommended size matches current size")
	}
	limited := corev1.ConditionFalse
	if n.limited {
		limited = corev1.ConditionTrue
	}
	c.condition(hpa, autoscalingv2.ScalingLimited, limited, n.limitReason, "%s", n.limitMessage)
	return n.replicas
}

// rescale sets the target's replicas through its scale subresource.
func (c *hpas) rescale(ctx context.Context, key string, hpa *autoscalingv2.HorizontalPodAutoscaler, scale *autoscalingv1.Scale, desired int32) error {
	prev := scale.Spec.Replicas
	scale = scale.DeepCopy()
	scale.Spec.Replicas = desired
	if err := c.updateScale(ctx, hpa, scale); err != nil {
		c.condition(hpa, autoscalingv2.AbleToScale, corev1.ConditionFalse, "FailedUpdateScale", "the HPA controller was unable to update the target scale: %v", err)
		return err
	}
	c.condition(hpa, autoscalingv2.AbleToScale, corev1.ConditionTrue, "SucceededRescale", "the HPA controller was able to update the target scale to %d", desired)
	var b autoscalingv2.HorizontalPodAutoscalerBehavior
	if hpa.Spec.Behavior != nil {
		b = *hpa.Spec.Behavior
	}
	c.history.scaled(key, prev, desired, rulesOf(b.ScaleUp, scaleUpDefault()), rulesOf(b.ScaleDown, scaleDownDefault()), c.now())
	c.logf("horizontalpodautoscaler %s: %s/%s from %d to %d replicas", key, hpa.Spec.ScaleTargetRef.Kind, hpa.Spec.ScaleTargetRef.Name, prev, desired)
	return nil
}

// replicasForMetrics is the most replicas any metric asks for, and the
// metrics' current values. A metric that fails counts only if none
// works, or if the others would scale down.
func (c *hpas) replicasForMetrics(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler, scale *autoscalingv1.Scale) (int32, []autoscalingv2.MetricStatus, error) {
	sel, err := labels.Parse(scale.Status.Selector)
	if err != nil || scale.Status.Selector == "" {
		c.condition(hpa, autoscalingv2.ScalingActive, corev1.ConditionFalse, "InvalidSelector", "the HPA target's scale is missing a selector")
		return 0, nil, fmt.Errorf("the target's scale has no selector %q", scale.Status.Selector)
	}
	statuses := make([]autoscalingv2.MetricStatus, len(hpa.Spec.Metrics))
	var replicas int32
	var firstErr error
	var failedReason, failedMessage, which string
	invalid := 0
	for i, spec := range hpa.Spec.Metrics {
		n, st, name, reason, err := c.replicasForMetric(ctx, hpa.Namespace, scale.Spec.Replicas, sel, spec)
		if err != nil {
			if invalid == 0 {
				firstErr, failedReason, failedMessage = err, reason, fmt.Sprintf("the HPA was unable to compute the replica count: %v", err)
			}
			invalid++
			continue
		}
		statuses[i] = st
		if replicas == 0 || n > replicas {
			replicas, which = n, name
		}
	}
	if invalid >= len(hpa.Spec.Metrics) || invalid > 0 && replicas < scale.Spec.Replicas {
		c.condition(hpa, autoscalingv2.ScalingActive, corev1.ConditionFalse, failedReason, "%s", failedMessage)
		return 0, statuses, firstErr
	}
	c.condition(hpa, autoscalingv2.ScalingActive, corev1.ConditionTrue, "ValidMetricFound", "the HPA was able to successfully calculate a replica count from %s", which)
	return replicas, statuses, nil
}

// replicasForMetric is one metric's replicas, its current value, its
// name for the conditions, and on failure the condition's reason.
func (c *hpas) replicasForMetric(ctx context.Context, ns string, current int32, sel labels.Selector, spec autoscalingv2.MetricSpec) (int32, autoscalingv2.MetricStatus, string, string, error) {
	if spec.Type != autoscalingv2.ResourceMetricSourceType || spec.Resource == nil {
		return 0, autoscalingv2.MetricStatus{}, "", "InvalidMetricSourceType", fmt.Errorf("metrics of type %s are not supported yet", spec.Type)
	}
	res, target := spec.Resource.Name, spec.Resource.Target
	usage, err := c.metrics.podUsage(ctx, ns, sel, res)
	if err != nil {
		return 0, autoscalingv2.MetricStatus{}, "", "FailedGetResourceMetric", fmt.Errorf("failed to get %s utilization: %w", res, err)
	}
	pods, err := c.pods.Pods(ns).List(sel)
	if err != nil {
		return 0, autoscalingv2.MetricStatus{}, "", "FailedGetResourceMetric", err
	}
	st := autoscalingv2.MetricStatus{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricStatus{Name: res}}
	now := c.now()
	if target.AverageValue != nil {
		n, avg, err := averageValueReplicas(current, target.AverageValue.MilliValue(), pods, usage, res, now)
		if err != nil {
			return 0, st, "", "FailedGetResourceMetric", fmt.Errorf("failed to get %s usage: %w", res, err)
		}
		st.Resource.Current.AverageValue = resource.NewMilliQuantity(avg, resource.DecimalSI)
		return n, st, fmt.Sprintf("%s resource", res), "", nil
	}
	if target.AverageUtilization == nil {
		return 0, st, "", "FailedGetResourceMetric", fmt.Errorf("invalid resource metric source: neither a utilization target nor a value target was set")
	}
	n, util, avg, err := utilizationReplicas(current, *target.AverageUtilization, pods, usage, res, now)
	if err != nil {
		return 0, st, "", "FailedGetResourceMetric", fmt.Errorf("failed to get %s utilization: %w", res, err)
	}
	st.Resource.Current.AverageUtilization, st.Resource.Current.AverageValue = &util, resource.NewMilliQuantity(avg, resource.DecimalSI)
	return n, st, fmt.Sprintf("%s resource utilization (percentage of request)", res), "", nil
}

// scalable are the kinds whose scale subresource the autoscaler uses.
var scalable = map[schema.GroupKind]bool{{Group: "apps", Kind: "Deployment"}: true, {Group: "apps", Kind: "ReplicaSet"}: true, {Group: "apps", Kind: "StatefulSet"}: true}

func targetKind(hpa *autoscalingv2.HorizontalPodAutoscaler) (schema.GroupKind, error) {
	ref := hpa.Spec.ScaleTargetRef
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	if err != nil {
		return schema.GroupKind{}, err
	}
	gk := schema.GroupKind{Group: gv.Group, Kind: ref.Kind}
	if gk.Group == "" { // no apiVersion: the apps kinds, by name
		gk.Group = "apps"
	}
	if !scalable[gk] {
		return gk, fmt.Errorf("%s has no scale subresource the autoscaler knows yet", gk)
	}
	return gk, nil
}

func (c *hpas) getScale(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler) (*autoscalingv1.Scale, error) {
	gk, err := targetKind(hpa)
	if err != nil {
		return nil, err
	}
	name, apps := hpa.Spec.ScaleTargetRef.Name, c.client.AppsV1()
	switch gk.Kind {
	case "Deployment":
		return apps.Deployments(hpa.Namespace).GetScale(ctx, name, metav1.GetOptions{})
	case "ReplicaSet":
		return apps.ReplicaSets(hpa.Namespace).GetScale(ctx, name, metav1.GetOptions{})
	}
	return apps.StatefulSets(hpa.Namespace).GetScale(ctx, name, metav1.GetOptions{})
}

func (c *hpas) updateScale(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler, scale *autoscalingv1.Scale) error {
	gk, err := targetKind(hpa)
	if err != nil {
		return err
	}
	name, apps, o := hpa.Spec.ScaleTargetRef.Name, c.client.AppsV1(), metav1.UpdateOptions{}
	switch gk.Kind {
	case "Deployment":
		_, err = apps.Deployments(hpa.Namespace).UpdateScale(ctx, name, scale, o)
	case "ReplicaSet":
		_, err = apps.ReplicaSets(hpa.Namespace).UpdateScale(ctx, name, scale, o)
	default:
		_, err = apps.StatefulSets(hpa.Namespace).UpdateScale(ctx, name, scale, o)
	}
	return err
}

// setStatus records the replicas and the metrics' values; a rescale is
// the last scale time.
func (c *hpas) setStatus(hpa *autoscalingv2.HorizontalPodAutoscaler, current, desired int32, metrics []autoscalingv2.MetricStatus, rescaled bool) {
	hpa.Status.CurrentReplicas, hpa.Status.DesiredReplicas = current, desired
	hpa.Status.CurrentMetrics = nil
	for _, m := range metrics {
		if m.Type != "" {
			hpa.Status.CurrentMetrics = append(hpa.Status.CurrentMetrics, m)
		}
	}
	hpa.Status.ObservedGeneration = ptrOf(hpa.Generation)
	if rescaled {
		t := metav1.NewTime(c.now().Truncate(time.Second))
		hpa.Status.LastScaleTime = &t
	}
}

// condition sets a condition, keeping its transition time while its
// status stays.
func (c *hpas) condition(hpa *autoscalingv2.HorizontalPodAutoscaler, typ autoscalingv2.HorizontalPodAutoscalerConditionType, status corev1.ConditionStatus, reason, format string, args ...any) {
	cond := autoscalingv2.HorizontalPodAutoscalerCondition{Type: typ, Status: status, Reason: reason, Message: fmt.Sprintf(format, args...),
		LastTransitionTime: metav1.NewTime(c.now().Truncate(time.Second))}
	for i, old := range hpa.Status.Conditions {
		if old.Type == typ {
			if old.Status == status {
				cond.LastTransitionTime = old.LastTransitionTime
			}
			hpa.Status.Conditions[i] = cond
			return
		}
	}
	hpa.Status.Conditions = append(hpa.Status.Conditions, cond)
}

// writeStatus writes hpa's status if it changed from cur's.
func (c *hpas) writeStatus(ctx context.Context, cur, hpa *autoscalingv2.HorizontalPodAutoscaler) error {
	if apiequality.Semantic.DeepEqual(cur.Status, hpa.Status) {
		return nil
	}
	_, err := c.client.AutoscalingV2().HorizontalPodAutoscalers(hpa.Namespace).UpdateStatus(ctx, hpa, metav1.UpdateOptions{})
	return err
}
