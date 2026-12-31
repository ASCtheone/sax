package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
)

// fakeMetrics is the metrics API: each pod's CPU in millicores.
type fakeMetrics struct {
	mu    sync.Mutex
	cpu   map[string]int64
	err   error
	clock func() time.Time
}

func (f *fakeMetrics) set(cpu map[string]int64, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cpu, f.err = cpu, err
}

func (f *fakeMetrics) podUsage(_ context.Context, _ string, sel labels.Selector, res corev1.ResourceName) (map[string]podUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]podUsage{}
	for name, v := range f.cpu {
		out[name] = podUsage{value: v, at: f.clock().Add(-10 * time.Second), window: 15 * time.Second}
	}
	return out, nil
}

// hpaEnv is an API server, a deployment "web" with two running pods
// requesting 100m of CPU, and the autoscaler on a clock the test moves.
type hpaEnv struct {
	*cluster
	h       *hpas
	metrics *fakeMetrics
	mu      sync.Mutex
	now     time.Time
}

func (e *hpaEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *hpaEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func newHPAEnv(t *testing.T) *hpaEnv {
	c := newCluster(t)
	e := &hpaEnv{cluster: c, now: calcNow}
	e.metrics = &fakeMetrics{clock: e.clock}
	d := newDeployment("web", 2, "nginx")
	d.Spec.Template.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("web-%d", i), Labels: map[string]string{"app": "web"}}, Spec: d.Spec.Template.Spec}
		p, err := c.client.CoreV1().Pods("default").Create(c.ctx, p, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		long := metav1.NewTime(calcNow.Add(-time.Hour))
		p.Status = corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &long,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: long}}}
		if _, err := c.client.CoreV1().Pods("default").UpdateStatus(c.ctx, p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	f := informers.NewSharedInformerFactory(c.client, 0)
	h, err := newHPAs(c.client, f, e.metrics, e.clock, c.logs.logf)
	if err != nil {
		t.Fatal(err)
	}
	e.h = h
	ctx, cancel := context.WithCancel(c.ctx)
	f.Start(ctx.Done())
	f.WaitForCacheSync(ctx.Done())
	t.Cleanup(func() { cancel(); h.q.ShutDown(); f.Shutdown() })
	return e
}

func (e *hpaEnv) createHPA(name, target string, minReplicas, maxReplicas int32) {
	e.t.Helper()
	hpa := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: target},
		MinReplicas:    &minReplicas, MaxReplicas: maxReplicas,
		Metrics: []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
			Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: ptr(int32(50))}}}},
	}}
	if _, err := e.client.AutoscalingV2().HorizontalPodAutoscalers("default").Create(e.ctx, hpa, metav1.CreateOptions{}); err != nil {
		e.t.Fatal(err)
	}
}

// sync runs the autoscaler once on name, its cache up to date first.
func (e *hpaEnv) sync(name string) *autoscalingv2.HorizontalPodAutoscaler {
	e.t.Helper()
	e.settle(name)
	if err := e.h.sync(e.ctx, "default/"+name); err != nil {
		e.t.Fatal(err)
	}
	e.settle(name)
	hpa, err := e.client.AutoscalingV2().HorizontalPodAutoscalers("default").Get(e.ctx, name, metav1.GetOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	return hpa
}

// settle waits for the autoscaler's cache to have name as stored.
func (e *hpaEnv) settle(name string) {
	e.t.Helper()
	e.eventually("the cache of "+name, func() (bool, string) {
		hpa, err := e.client.AutoscalingV2().HorizontalPodAutoscalers("default").Get(e.ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		cached, err := e.h.hpas.HorizontalPodAutoscalers("default").Get(name)
		return err == nil && cached.ResourceVersion == hpa.ResourceVersion, fmt.Sprint(err)
	})
}

func (e *hpaEnv) replicas() int32 { return *e.deployment("default", "web").Spec.Replicas }

func hpaCondition(hpa *autoscalingv2.HorizontalPodAutoscaler, typ autoscalingv2.HorizontalPodAutoscalerConditionType) string {
	for _, c := range hpa.Status.Conditions {
		if c.Type == typ {
			return string(c.Status) + " " + c.Reason
		}
	}
	return ""
}

func TestHPAScalesUpAndStabilizesDown(t *testing.T) {
	e := newHPAEnv(t)
	e.createHPA("web", "web", 1, 5)
	e.metrics.set(map[string]int64{"web-0": 100, "web-1": 100}, nil) // 100% of 100m, against 50%
	hpa := e.sync("web")
	if e.replicas() != 4 || hpa.Status.DesiredReplicas != 4 || hpa.Status.CurrentReplicas != 2 || hpa.Status.LastScaleTime == nil {
		t.Fatalf("scale up: %d replicas, status %+v", e.replicas(), hpa.Status)
	}
	if m := hpa.Status.CurrentMetrics; len(m) != 1 || *m[0].Resource.Current.AverageUtilization != 100 || m[0].Resource.Current.AverageValue.String() != "100m" {
		t.Errorf("current metrics %+v", m)
	}
	for typ, want := range map[autoscalingv2.HorizontalPodAutoscalerConditionType]string{
		autoscalingv2.AbleToScale: "True SucceededRescale", autoscalingv2.ScalingActive: "True ValidMetricFound", autoscalingv2.ScalingLimited: "False DesiredWithinRange",
	} {
		if got := hpaCondition(hpa, typ); got != want {
			t.Errorf("%s: %q, want %q", typ, got, want)
		}
	}
	if *hpa.Status.ObservedGeneration != hpa.Generation {
		t.Errorf("observed generation %d", *hpa.Status.ObservedGeneration)
	}
	// idle a minute later: the 300s window holds it at 4
	e.metrics.set(map[string]int64{"web-0": 5, "web-1": 5}, nil)
	e.advance(time.Minute)
	if hpa = e.sync("web"); e.replicas() != 4 || hpaCondition(hpa, autoscalingv2.AbleToScale) != "True ScaleDownStabilized" {
		t.Fatalf("within the window: %d, %v", e.replicas(), hpa.Status.Conditions)
	}
	// past it: down to the minimum
	e.advance(5 * time.Minute)
	if hpa = e.sync("web"); e.replicas() != 1 || hpa.Status.DesiredReplicas != 1 {
		t.Fatalf("past the window: %d, %+v", e.replicas(), hpa.Status)
	}
	// steady: nothing to do
	e.advance(time.Minute)
	if hpa = e.sync("web"); e.replicas() != 1 || hpaCondition(hpa, autoscalingv2.AbleToScale) != "True ReadyForNewScale" {
		t.Fatalf("steady: %d, %v", e.replicas(), hpa.Status.Conditions)
	}
}

func TestHPAFailures(t *testing.T) {
	e := newHPAEnv(t)
	e.createHPA("web", "web", 1, 5)
	// the metrics API fails: no scale, ScalingActive false
	e.metrics.set(nil, errors.New("no metrics yet"))
	hpa := e.sync("web")
	if e.replicas() != 2 || hpaCondition(hpa, autoscalingv2.ScalingActive) != "False FailedGetResourceMetric" {
		t.Fatalf("no metrics: %d %v", e.replicas(), hpa.Status.Conditions)
	}
	// a target without a scale
	e.createHPA("none", "nope", 1, 5)
	if hpa = e.sync("none"); hpaCondition(hpa, autoscalingv2.AbleToScale) != "False FailedGetScale" {
		t.Fatalf("no target: %v", hpa.Status.Conditions)
	}
	// above the maximum: down to it, whatever the metrics
	e.createHPA("low", "web", 1, 1)
	if hpa = e.sync("low"); e.replicas() != 1 || hpa.Status.DesiredReplicas != 1 {
		t.Fatalf("above max: %d %+v", e.replicas(), hpa.Status)
	}
	// below the minimum: up to it
	e.createHPA("high", "web", 3, 5)
	if hpa = e.sync("high"); e.replicas() != 3 {
		t.Fatalf("below min: %d", e.replicas())
	}
	// a target at zero: scaling is off
	e.change("default", "web", func(d *appsv1.Deployment) { d.Spec.Replicas = ptr(int32(0)) })
	if hpa = e.sync("high"); e.replicas() != 0 || hpaCondition(hpa, autoscalingv2.ScalingActive) != "False ScalingDisabled" {
		t.Fatalf("at zero: %d %v", e.replicas(), hpa.Status.Conditions)
	}
	// a deleted autoscaler is forgotten
	if err := e.client.AutoscalingV2().HorizontalPodAutoscalers("default").Delete(e.ctx, "high", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("the deletion seen", func() (bool, string) {
		_, err := e.h.hpas.HorizontalPodAutoscalers("default").Get("high")
		return err != nil, ""
	})
	if err := e.h.sync(e.ctx, "default/high"); err != nil {
		t.Fatal(err)
	}
}

func TestHPATargetKinds(t *testing.T) {
	for _, tc := range []struct {
		apiVersion, kind string
		ok               bool
	}{
		{"apps/v1", "Deployment", true}, {"", "ReplicaSet", true}, {"apps/v1", "StatefulSet", true},
		{"v1", "ReplicationController", false}, {"example.com/v1", "Widget", false}, {"a/b/c", "Deployment", false},
	} {
		hpa := &autoscalingv2.HorizontalPodAutoscaler{}
		hpa.Spec.ScaleTargetRef = autoscalingv2.CrossVersionObjectReference{APIVersion: tc.apiVersion, Kind: tc.kind}
		if _, err := targetKind(hpa); (err == nil) != tc.ok {
			t.Errorf("%s %s: %v", tc.apiVersion, tc.kind, err)
		}
	}
}

// TestHPAMetricKinds: an average value target, a metric type not served
// (which doesn't stop the others scaling up), a ReplicaSet's scale, and
// the metrics API through the client.
func TestHPAMetricKinds(t *testing.T) {
	e := newHPAEnv(t)
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "rs"}, Spec: appsv1.ReplicaSetSpec{Replicas: ptr(int32(2)),
		Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, Template: template("web", "nginx")}}
	if _, err := e.client.AppsV1().ReplicaSets("default").Create(e.ctx, rs, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	hpa := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "avg"}, Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "rs"}, MaxReplicas: 10,
		Metrics: []autoscalingv2.MetricSpec{
			{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: ptr(resource.MustParse("50m"))}}},
			{Type: autoscalingv2.PodsMetricSourceType, Pods: &autoscalingv2.PodsMetricSource{Metric: autoscalingv2.MetricIdentifier{Name: "qps"},
				Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: ptr(resource.MustParse("1"))}}},
		}}}
	if _, err := e.client.AutoscalingV2().HorizontalPodAutoscalers("default").Create(e.ctx, hpa, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.metrics.set(map[string]int64{"web-0": 100, "web-1": 100}, nil)
	got := e.sync("avg")
	scaled, err := e.client.AppsV1().ReplicaSets("default").Get(e.ctx, "rs", metav1.GetOptions{})
	if err != nil || *scaled.Spec.Replicas != 4 || hpaCondition(got, autoscalingv2.ScalingActive) != "True ValidMetricFound" ||
		len(got.Status.CurrentMetrics) != 1 || got.Status.CurrentMetrics[0].Resource.Current.AverageValue.String() != "100m" {
		t.Fatalf("average value: %v %+v", err, got.Status)
	}
	// the metrics API itself, which has no figures without agents
	m, err := newMetricsAPI(e.client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.podUsage(e.ctx, "default", labels.Everything(), corev1.ResourceCPU); err == nil || !strings.Contains(err.Error(), "no metrics returned") {
		t.Errorf("no figures: %v", err)
	}
}
