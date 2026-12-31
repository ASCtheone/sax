package controller

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
)

var calcNow = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// calcPod is a pod for the calculator: its phase, readiness and request.
type calcPod struct {
	phase   corev1.PodPhase
	ready   corev1.ConditionStatus // "": no Ready condition
	started time.Duration          // before calcNow; 0: an hour
	readyAt time.Duration          // the Ready condition's transition, before calcNow; 0: started
	request string                 // "": none
	deleted bool
}

func (cp calcPod) pod(i int, res corev1.ResourceName) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("p%d", i)}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c"}}}}
	if cp.request != "" {
		p.Spec.Containers[0].Resources.Requests = corev1.ResourceList{res: resource.MustParse(cp.request)}
	}
	p.Status.Phase = corev1.PodRunning
	if cp.phase != "" {
		p.Status.Phase = cp.phase
	}
	started := cp.started
	if started == 0 {
		started = time.Hour
	}
	p.Status.StartTime = &metav1.Time{Time: calcNow.Add(-started)}
	readyAt := cp.readyAt
	if readyAt == 0 {
		readyAt = started
	}
	if cp.ready != "" {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: cp.ready, LastTransitionTime: metav1.Time{Time: calcNow.Add(-readyAt)}}}
	}
	if cp.deleted {
		p.DeletionTimestamp = &metav1.Time{Time: calcNow}
	}
	return p
}

// readyPods are n ready, running pods requesting req.
func readyPods(n int, req string) []calcPod {
	out := make([]calcPod, n)
	for i := range out {
		out[i] = calcPod{ready: corev1.ConditionTrue, request: req}
	}
	return out
}

// TestReplicaCalc follows Kubernetes' replica_calculator_test cases.
func TestReplicaCalc(t *testing.T) {
	notReady := calcPod{ready: corev1.ConditionFalse, request: "1"}
	ready := calcPod{ready: corev1.ConditionTrue, request: "1"}
	for _, tc := range []struct {
		name     string
		current  int32
		pods     []calcPod
		usage    []int64 // millis, by pod index; -1: no metrics
		res      corev1.ResourceName
		target   int32 // utilization percent; 0: averageValue
		value    string
		want     int32
		wantUtil int32
		wantAvg  int64
		err      string
	}{
		{name: "scale up", current: 3, pods: readyPods(3, "1"), usage: []int64{300, 500, 700}, target: 30, want: 5, wantUtil: 50, wantAvg: 500},
		{name: "scale up, unready damps", current: 3, pods: []calcPod{notReady, ready, ready}, usage: []int64{300, 500, 700}, target: 30, want: 4, wantUtil: 60, wantAvg: 600},
		{name: "scale up, unready stops it", current: 3, pods: []calcPod{ready, notReady, notReady}, usage: []int64{400, 500, 700}, target: 30, want: 3, wantUtil: 40},
		{name: "scale up, a pending pod is unready", current: 3, pods: []calcPod{{phase: corev1.PodPending, request: "1"}, ready, ready}, usage: []int64{-1, 500, 700}, target: 30, want: 4, wantUtil: 60},
		{name: "scale up, missing metrics count as idle", current: 4, pods: readyPods(4, "1"), usage: []int64{1000, 1000, 1000, -1}, target: 50, want: 6, wantUtil: 100},
		{name: "scale up, deleted and failed pods left out", current: 3, pods: []calcPod{{deleted: true, request: "1", ready: corev1.ConditionTrue},
			{phase: corev1.PodFailed, request: "1"}, ready}, usage: []int64{900, 900, 900}, target: 30, want: 3, wantUtil: 90},
		{name: "scale down", current: 5, pods: readyPods(5, "1"), usage: []int64{100, 300, 500, 250, 250}, target: 50, want: 3, wantUtil: 28},
		{name: "scale down, missing metrics count as full", current: 4, pods: readyPods(4, "1"), usage: []int64{100, 100, 100, -1}, target: 50, want: 3, wantUtil: 10},
		{name: "scale down, unready ignored", current: 5, pods: []calcPod{ready, ready, ready, notReady, notReady}, usage: []int64{100, 300, 500, 250, 250}, target: 50, want: 2, wantUtil: 30},
		{name: "within tolerance", current: 3, pods: readyPods(3, "1"), usage: []int64{1010, 1030, 1020}, target: 100, want: 3, wantUtil: 102},
		{name: "within tolerance with missing", current: 3, pods: readyPods(3, "1"), usage: []int64{1000, 1100, -1}, target: 100, want: 3, wantUtil: 105},
		{name: "missing would reverse it", current: 2, pods: readyPods(2, "1"), usage: []int64{1100, -1}, target: 100, want: 2, wantUtil: 110},
		{name: "a young pod's sample before it was ready", current: 2, pods: []calcPod{{ready: corev1.ConditionTrue, request: "1", started: time.Minute, readyAt: 5 * time.Second}, ready},
			usage: []int64{2000, 500}, target: 50, want: 2, wantUtil: 50},
		{name: "an old pod that was never ready", current: 2, pods: []calcPod{{ready: corev1.ConditionFalse, request: "1", readyAt: time.Hour - 10*time.Second}, ready},
			usage: []int64{2000, 1000}, target: 50, want: 2, wantUtil: 100}, // counted idle: at the target
		{name: "an old pod that became unready counts", current: 2, pods: []calcPod{{ready: corev1.ConditionFalse, request: "1", readyAt: time.Minute}, ready},
			usage: []int64{1000, 1000}, target: 50, want: 4, wantUtil: 100},
		{name: "a pod without a start time is unready", current: 1, pods: []calcPod{{request: "1"}}, usage: []int64{1000}, target: 50, err: "did not receive metrics"},
		{name: "memory has no readiness rule", current: 2, res: corev1.ResourceMemory, pods: []calcPod{{ready: corev1.ConditionFalse, request: "1000"}, {request: "1000"}},
			usage: []int64{2_000_000, 2_000_000}, target: 50, want: 8, wantUtil: 200},
		{name: "average value", current: 3, pods: readyPods(3, ""), usage: []int64{100, 200, 300}, value: "100m", want: 6, wantAvg: 200},
		{name: "average value, scale down with missing", current: 4, pods: readyPods(4, ""), usage: []int64{10, 10, 10, -1}, value: "100m", want: 2, wantAvg: 10},
		{name: "average value, within tolerance", current: 3, pods: readyPods(3, ""), usage: []int64{100, 105, 95}, value: "100m", want: 3, wantAvg: 100},
		{name: "no pods", current: 1, target: 50, err: "no pods returned"},
		{name: "no metrics", current: 1, pods: readyPods(1, "1"), usage: []int64{-1}, target: 50, err: "did not receive metrics"},
		{name: "no request", current: 1, pods: readyPods(1, ""), usage: []int64{100}, target: 50, err: "missing request for cpu in container c of Pod p0"},
		{name: "average value, no pods", current: 1, value: "1", err: "no pods returned"},
		{name: "average value, no metrics", current: 1, pods: readyPods(1, ""), usage: []int64{-1}, value: "1", err: "did not receive metrics"},
	} {
		res := tc.res
		if res == "" {
			res = corev1.ResourceCPU
		}
		var pods []*corev1.Pod
		usage := map[string]podUsage{}
		for i, cp := range tc.pods {
			pods = append(pods, cp.pod(i, res))
			if tc.usage[i] >= 0 {
				usage[pods[i].Name] = podUsage{value: tc.usage[i], at: calcNow.Add(-10 * time.Second), window: 15 * time.Second}
			}
		}
		var got, util int32
		var avg int64
		var err error
		if tc.value != "" {
			q := resource.MustParse(tc.value)
			got, avg, err = averageValueReplicas(tc.current, q.MilliValue(), pods, usage, res, calcNow)
		} else {
			got, util, avg, err = utilizationReplicas(tc.current, tc.target, pods, usage, res, calcNow)
		}
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err %v, want %q", tc.name, err, tc.err)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case got != tc.want || util != tc.wantUtil || tc.wantAvg != 0 && avg != tc.wantAvg:
			t.Errorf("%s: %d replicas at %d%% (avg %d), want %d at %d%% (avg %d)", tc.name, got, util, avg, tc.want, tc.wantUtil, tc.wantAvg)
		}
	}
}

func TestUtilizationRatioNoMatch(t *testing.T) {
	if _, _, _, err := utilizationRatio(map[string]int64{"a": 1}, map[string]int64{"b": 1}, 50); err == nil {
		t.Error("usage of no known pod")
	}
}

func TestUsageOf(t *testing.T) {
	q := func(cpu string) corev1.ResourceList {
		return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}
	}
	items := []metricsv1beta1.PodMetrics{
		{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Timestamp: metav1.Time{Time: calcNow}, Window: metav1.Duration{Duration: time.Minute},
			Containers: []metricsv1beta1.ContainerMetrics{{Name: "x", Usage: q("100m")}, {Name: "y", Usage: q("250m")}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "partial"}, Containers: []metricsv1beta1.ContainerMetrics{{Name: "x", Usage: q("1")}, {Name: "y"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "empty"}},
	}
	got := usageOf(items, corev1.ResourceCPU)
	if len(got) != 1 || got["a"].value != 350 || got["a"].window != time.Minute || !got["a"].at.Equal(calcNow) {
		t.Errorf("%+v", got)
	}
}
