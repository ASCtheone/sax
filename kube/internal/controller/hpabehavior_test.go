package controller

import (
	"testing"
	"time"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
)

func hpaWith(maxReplicas int32, b *autoscalingv2.HorizontalPodAutoscalerBehavior) *autoscalingv2.HorizontalPodAutoscaler {
	h := &autoscalingv2.HorizontalPodAutoscaler{}
	h.Spec.MaxReplicas, h.Spec.Behavior = maxReplicas, b
	return h
}

// TestStabilizationWindow: a scale down waits for the highest
// recommendation of the last 300 seconds; a scale up goes at once.
func TestStabilizationWindow(t *testing.T) {
	h := newHPAHistory()
	hpa := hpaWith(10, nil)
	at := calcNow
	steps := []struct {
		after         time.Duration
		current, want int32 // the metrics' count, then what normalize gives
		desired       int32
		reason        string
	}{
		{0, 4, 4, 4, "DesiredWithinRange"},
		{60 * time.Second, 4, 1, 4, "DesiredWithinRange"},    // 4 is in the window
		{200 * time.Second, 4, 2, 4, "DesiredWithinRange"},   // still
		{301 * time.Second, 4, 2, 2, "DesiredWithinRange"},   // 4 left it: the highest since is 2
		{400 * time.Second, 2, 9, 6, "ScaleUpLimit"},         // up at once, by 4 pods or double
		{401 * time.Second, 6, 20, 6, "ScaleUpLimit"},        // the period's scale counts
		{420 * time.Second, 6, 20, 10, "TooManyReplicas"},    // a new period, up to the maximum
		{440 * time.Second, 10, 1, 10, "DesiredWithinRange"}, // a scale down waits again
	}
	for i, s := range steps {
		now := at.Add(s.after)
		n := h.normalize("ns/h", hpa, s.current, s.want, 1, now)
		if n.replicas != s.desired || n.limitReason != s.reason {
			t.Fatalf("step %d: %d (%s), want %d (%s)", i, n.replicas, n.limitReason, s.desired, s.reason)
		}
		if n.replicas != s.current {
			h.scaled("ns/h", s.current, n.replicas, n.upRules, n.downRules, now)
		}
	}
	h.forget("ns/h")
	if len(h.recs) != 0 || len(h.ups) != 0 {
		t.Error("forgotten history kept")
	}
}

func TestScalingPolicies(t *testing.T) {
	window := func(s int32) *int32 { return &s }
	pods := func(v, period int32) autoscalingv2.HPAScalingPolicy {
		return autoscalingv2.HPAScalingPolicy{Type: autoscalingv2.PodsScalingPolicy, Value: v, PeriodSeconds: period}
	}
	percent := func(v, period int32) autoscalingv2.HPAScalingPolicy {
		return autoscalingv2.HPAScalingPolicy{Type: autoscalingv2.PercentScalingPolicy, Value: v, PeriodSeconds: period}
	}
	rules := func(sel autoscalingv2.ScalingPolicySelect, ps ...autoscalingv2.HPAScalingPolicy) *autoscalingv2.HPAScalingRules {
		return &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: window(0), SelectPolicy: &sel, Policies: ps}
	}
	for _, tc := range []struct {
		name                     string
		up, down                 *autoscalingv2.HPAScalingRules
		current, desired, minRep int32
		events                   []int32 // earlier scales (by change) within the period
		want                     int32
		reason                   string
	}{
		{"up: the most of two policies", rules(autoscalingv2.MaxChangePolicySelect, pods(1, 60), percent(50, 60)), nil, 4, 10, 1, nil, 6, "ScaleUpLimit"},
		{"up: the least of two policies", rules(autoscalingv2.MinChangePolicySelect, pods(1, 60), percent(50, 60)), nil, 4, 10, 1, nil, 5, "ScaleUpLimit"},
		{"up: disabled", rules(autoscalingv2.DisabledPolicySelect, pods(1, 60)), nil, 4, 10, 1, nil, 4, "ScaleUpLimit"},
		{"up: an earlier scale in the period", rules(autoscalingv2.MaxChangePolicySelect, pods(2, 60)), nil, 4, 10, 1, []int32{2}, 4, "ScaleUpLimit"},
		{"up: within the rate", rules(autoscalingv2.MaxChangePolicySelect, pods(10, 60)), nil, 4, 6, 1, nil, 6, "DesiredWithinRange"},
		{"down: by half at most", nil, rules(autoscalingv2.MaxChangePolicySelect, percent(50, 60)), 10, 1, 1, nil, 5, "ScaleDownLimit"},
		{"down: the least change", nil, rules(autoscalingv2.MinChangePolicySelect, percent(50, 60), pods(1, 60)), 10, 1, 1, nil, 9, "ScaleDownLimit"},
		{"down: disabled", nil, rules(autoscalingv2.DisabledPolicySelect, pods(1, 60)), 10, 1, 1, nil, 10, "ScaleDownLimit"},
		{"down: an earlier scale in the period", nil, rules(autoscalingv2.MaxChangePolicySelect, pods(3, 60)), 7, 1, 1, []int32{-3}, 7, "ScaleDownLimit"},
		{"down: to the minimum", nil, rules(autoscalingv2.MaxChangePolicySelect, percent(100, 15)), 10, 1, 3, nil, 3, "TooFewReplicas"},
	} {
		h := newHPAHistory()
		hpa := hpaWith(20, &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleUp: tc.up, ScaleDown: tc.down})
		if tc.down != nil {
			hpa.Spec.Behavior.ScaleDown.StabilizationWindowSeconds = window(0)
		}
		for _, change := range tc.events {
			n := h.normalize("k", hpa, tc.current-change, tc.current, tc.minRep, calcNow.Add(-10*time.Second))
			h.scaled("k", tc.current-change, tc.current, n.upRules, n.downRules, calcNow.Add(-10*time.Second))
		}
		n := h.normalize("k", hpa, tc.current, tc.desired, tc.minRep, calcNow)
		if n.replicas != tc.want || n.limitReason != tc.reason || n.limited != (tc.want != tc.desired) {
			t.Errorf("%s: %d (%s, limited %v), want %d (%s)", tc.name, n.replicas, n.limitReason, n.limited, tc.want, tc.reason)
		}
	}
}

func TestRulesOf(t *testing.T) {
	r := rulesOf(&autoscalingv2.HPAScalingRules{}, scaleDownDefault())
	if *r.StabilizationWindowSeconds != defaultDownscaleWindow || *r.SelectPolicy != autoscalingv2.MaxChangePolicySelect || len(r.Policies) != 1 {
		t.Errorf("%+v", r)
	}
}
