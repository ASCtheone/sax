package controller

import (
	"math"
	"slices"
	"sync"
	"time"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
)

// defaultDownscaleWindow is how long a scale down waits for the highest
// recommendation of the window, without a behavior that says (Kubernetes'
// --horizontal-pod-autoscaler-downscale-stabilization).
const defaultDownscaleWindow = 300

// scaleUpDefault and scaleDownDefault are Kubernetes' rules where an
// autoscaler's behavior has none.
func scaleUpDefault() *autoscalingv2.HPAScalingRules {
	return &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptrOf(int32(0)), SelectPolicy: ptrOf(autoscalingv2.MaxChangePolicySelect),
		Policies: []autoscalingv2.HPAScalingPolicy{{Type: autoscalingv2.PodsScalingPolicy, Value: 4, PeriodSeconds: 15}, {Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15}}}
}

func scaleDownDefault() *autoscalingv2.HPAScalingRules {
	return &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptrOf(int32(defaultDownscaleWindow)), SelectPolicy: ptrOf(autoscalingv2.MaxChangePolicySelect),
		Policies: []autoscalingv2.HPAScalingPolicy{{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15}}}
}

func ptrOf[T any](v T) *T { return &v }

// rulesOf is r completed with def's values.
func rulesOf(r, def *autoscalingv2.HPAScalingRules) *autoscalingv2.HPAScalingRules {
	if r == nil {
		return def
	}
	out := r.DeepCopy()
	if out.StabilizationWindowSeconds == nil {
		out.StabilizationWindowSeconds = def.StabilizationWindowSeconds
	}
	if out.SelectPolicy == nil {
		out.SelectPolicy = def.SelectPolicy
	}
	if len(out.Policies) == 0 {
		out.Policies = def.Policies
	}
	return out
}

// recommendation is a replica count the metrics asked for, and when.
type recommendation struct {
	replicas int32
	at       time.Time
}

// scaleEvent is a scale by change replicas (up or down), and when.
type scaleEvent struct {
	change int32
	at     time.Time
}

// hpaHistory is what an autoscaler remembers between syncs: its recent
// recommendations, for the stabilization windows, and its scales, for the
// rate policies. It lives in memory, as Kubernetes' does: a new leader
// starts afresh.
type hpaHistory struct {
	mu         sync.Mutex
	recs       map[string][]recommendation
	ups, downs map[string][]scaleEvent
}

func newHPAHistory() *hpaHistory {
	return &hpaHistory{recs: map[string][]recommendation{}, ups: map[string][]scaleEvent{}, downs: map[string][]scaleEvent{}}
}

// forget drops a deleted autoscaler's history.
func (h *hpaHistory) forget(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.recs, key)
	delete(h.ups, key)
	delete(h.downs, key)
}

// normalized is a desired count after the behavior: the stabilization
// windows, then min/max and the rate policies; and why, as conditions.
type normalized struct {
	replicas                       int32
	stabilized                     bool
	stableReason, stableMessage    string
	limited                        bool
	limitReason, limitMessage      string
	upRules, downRules             *autoscalingv2.HPAScalingRules
	minReplicas, maxReplicas, curr int32
}

// normalize applies hpa's behavior to desired, the metrics' count, and
// records desired as a recommendation at now.
func (h *hpaHistory) normalize(key string, hpa *autoscalingv2.HorizontalPodAutoscaler, current, desired, minReplicas int32, now time.Time) normalized {
	var b autoscalingv2.HorizontalPodAutoscalerBehavior
	if hpa.Spec.Behavior != nil {
		b = *hpa.Spec.Behavior
	}
	n := normalized{upRules: rulesOf(b.ScaleUp, scaleUpDefault()), downRules: rulesOf(b.ScaleDown, scaleDownDefault()),
		minReplicas: minReplicas, maxReplicas: hpa.Spec.MaxReplicas, curr: current}
	h.mu.Lock()
	defer h.mu.Unlock()
	stable := h.stabilize(key, n, desired, now)
	n.stabilized = stable != desired
	if desired >= current {
		n.stableReason, n.stableMessage = "ScaleUpStabilized", "recent recommendations were lower than current one, applying the lowest recent recommendation"
	} else {
		n.stableReason, n.stableMessage = "ScaleDownStabilized", "recent recommendations were higher than current one, applying the highest recent recommendation"
	}
	n.replicas, n.limitReason, n.limitMessage = h.limitRate(key, n, stable, now)
	n.limited = n.replicas != stable
	return n
}

// stabilize is current brought up to the lowest recommendation in the
// scale-up window and down to the highest in the scale-down window, as
// Kubernetes does; desired joins the recommendations.
func (h *hpaHistory) stabilize(key string, n normalized, desired int32, now time.Time) int32 {
	upCut := now.Add(-time.Duration(*n.upRules.StabilizationWindowSeconds) * time.Second)
	downCut := now.Add(-time.Duration(*n.downRules.StabilizationWindowSeconds) * time.Second)
	up, down := desired, desired
	old := -1
	for i, r := range h.recs[key] {
		if r.at.After(upCut) {
			up = min(up, r.replicas)
		}
		if r.at.After(downCut) {
			down = max(down, r.replicas)
		}
		if r.at.Before(upCut) && r.at.Before(downCut) {
			old = i
		}
	}
	rec := recommendation{desired, now}
	if old >= 0 {
		h.recs[key][old] = rec
	} else {
		h.recs[key] = append(h.recs[key], rec)
	}
	return min(max(n.curr, up), down)
}

// limitRate keeps desired within min, max and the rate policies.
func (h *hpaHistory) limitRate(key string, n normalized, desired int32, now time.Time) (int32, string, string) {
	switch {
	case desired > n.curr:
		limit := max(scaleUpLimit(n.curr, h.ups[key], h.downs[key], n.upRules, now), n.curr)
		if n.maxReplicas > limit {
			if desired > limit {
				return limit, "ScaleUpLimit", "the desired replica count is increasing faster than the maximum scale rate"
			}
		} else if desired > n.maxReplicas {
			return n.maxReplicas, "TooManyReplicas", "the desired replica count is more than the maximum replica count"
		}
	case desired < n.curr:
		limit := min(scaleDownLimit(n.curr, h.ups[key], h.downs[key], n.downRules, now), n.curr)
		if n.minReplicas < limit {
			if desired < limit {
				return limit, "ScaleDownLimit", "the desired replica count is decreasing faster than the maximum scale rate"
			}
		} else if desired < n.minReplicas {
			return n.minReplicas, "TooFewReplicas", "the desired replica count is less than the minimum replica count"
		}
	}
	return desired, "DesiredWithinRange", "the desired count is within the acceptable range"
}

// changeIn is the replicas events added (or removed) in the period up to
// now.
func changeIn(events []scaleEvent, periodSeconds int32, now time.Time) int32 {
	cut := now.Add(-time.Duration(periodSeconds) * time.Second)
	var n int32
	for _, e := range events {
		if e.at.After(cut) {
			n += e.change
		}
	}
	return n
}

// scaleUpLimit is the most replicas the scale-up policies allow now: from
// each policy's period's start, the most (Max) or least (Min) of them.
func scaleUpLimit(current int32, ups, downs []scaleEvent, r *autoscalingv2.HPAScalingRules, now time.Time) int32 {
	if *r.SelectPolicy == autoscalingv2.DisabledPolicySelect {
		return current
	}
	pick, result := maxInt32, int32(math.MinInt32)
	if *r.SelectPolicy == autoscalingv2.MinChangePolicySelect {
		pick, result = minInt32, math.MaxInt32
	}
	for _, p := range r.Policies {
		start := current - changeIn(ups, p.PeriodSeconds, now) + changeIn(downs, p.PeriodSeconds, now)
		proposed := start + p.Value
		if p.Type == autoscalingv2.PercentScalingPolicy {
			proposed = int32(math.Ceil(float64(start) * (1 + float64(p.Value)/100)))
		}
		result = pick(result, proposed)
	}
	return result
}

// scaleDownLimit is the fewest replicas the scale-down policies allow now.
func scaleDownLimit(current int32, ups, downs []scaleEvent, r *autoscalingv2.HPAScalingRules, now time.Time) int32 {
	if *r.SelectPolicy == autoscalingv2.DisabledPolicySelect {
		return current
	}
	pick, result := minInt32, int32(math.MaxInt32)
	if *r.SelectPolicy == autoscalingv2.MinChangePolicySelect {
		pick, result = maxInt32, math.MinInt32
	}
	for _, p := range r.Policies {
		start := current - changeIn(ups, p.PeriodSeconds, now) + changeIn(downs, p.PeriodSeconds, now)
		proposed := start - p.Value
		if p.Type == autoscalingv2.PercentScalingPolicy {
			proposed = int32(float64(start) * (1 - float64(p.Value)/100))
		}
		result = pick(result, proposed)
	}
	return result
}

// scaled records a scale from prev to next at now, dropping the events
// older than the rules' longest period.
func (h *hpaHistory) scaled(key string, prev, next int32, up, down *autoscalingv2.HPAScalingRules, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	events, rules, change := h.ups, up, next-prev
	if next < prev {
		events, rules, change = h.downs, down, prev-next
	}
	var longest int32
	for _, p := range rules.Policies {
		longest = max(longest, p.PeriodSeconds)
	}
	cut := now.Add(-time.Duration(longest) * time.Second)
	events[key] = append(slices.DeleteFunc(events[key], func(e scaleEvent) bool { return !e.at.After(cut) }), scaleEvent{change, now})
}

func minInt32(a, b int32) int32 { return min(a, b) }
func maxInt32(a, b int32) int32 { return max(a, b) }
