package controller

import (
	"errors"
	"fmt"
	"math"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// The autoscaler's replica count from resource metrics, as Kubernetes'
// replica_calculator works it out: desired = ceil(current × usage /
// target), within a tolerance, with pods that are unready or lack metrics
// counted so as to damp a change, never to reverse it.
const (
	// hpaTolerance is how far from the target usage may be before a scale.
	hpaTolerance = 0.1
	// cpuInitializationPeriod: a pod this young has its CPU counted only
	// once it is ready and a sample since is in.
	cpuInitializationPeriod = 5 * time.Minute
	// initialReadinessDelay: a pod unready this soon after it started may
	// have never been ready yet, and is left out.
	initialReadinessDelay = 30 * time.Second
)

// podUsage is a pod's usage of a resource (its containers' together, in
// thousandths: millicores, or millibytes as Kubernetes counts memory), as
// sampled at at over window.
type podUsage struct {
	value  int64
	at     time.Time
	window time.Duration
}

var (
	errNoPods    = errors.New("no pods returned by selector while calculating replica count")
	errNoMetrics = errors.New("did not receive metrics for targeted pods (pods might be unready)")
)

// podGroups sorts the target's pods: ready ones with metrics count; the
// unready and those without metrics are damped; deleted and failed ones
// are left out.
type podGroups struct {
	ready            int
	unready, missing map[string]bool
}

func groupPods(pods []*corev1.Pod, usage map[string]podUsage, res corev1.ResourceName, now time.Time) podGroups {
	g := podGroups{unready: map[string]bool{}, missing: map[string]bool{}}
	for _, p := range pods {
		switch {
		case p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodFailed:
			continue
		case p.Status.Phase == corev1.PodPending:
			g.unready[p.Name] = true
			continue
		}
		u, ok := usage[p.Name]
		if !ok {
			g.missing[p.Name] = true
			continue
		}
		if res == corev1.ResourceCPU && cpuUnready(p, u, now) {
			g.unready[p.Name] = true
			continue
		}
		g.ready++
	}
	return g
}

// cpuUnready is whether a pod's CPU sample is left out: a young pod's
// until it is ready and sampled since, an older one's while it has never
// been ready.
func cpuUnready(p *corev1.Pod, u podUsage, now time.Time) bool {
	var ready *corev1.PodCondition
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == corev1.PodReady {
			ready = &p.Status.Conditions[i]
		}
	}
	if ready == nil || p.Status.StartTime == nil {
		return true
	}
	start := p.Status.StartTime.Time
	if start.Add(cpuInitializationPeriod).After(now) {
		return ready.Status == corev1.ConditionFalse || u.at.Before(ready.LastTransitionTime.Add(u.window))
	}
	return ready.Status == corev1.ConditionFalse && start.Add(initialReadinessDelay).After(ready.LastTransitionTime.Time)
}

// countedUsage is the usage of the pods that count: not unready.
func countedUsage(usage map[string]podUsage, g podGroups, pods []*corev1.Pod) map[string]int64 {
	live := map[string]bool{}
	for _, p := range pods {
		if p.DeletionTimestamp == nil && p.Status.Phase != corev1.PodFailed {
			live[p.Name] = true
		}
	}
	out := map[string]int64{}
	for name, u := range usage {
		if live[name] && !g.unready[name] {
			out[name] = u.value
		}
	}
	return out
}

// hpaPodRequests is each pod's request of res (its containers'), in
// thousandths; a container without one is an error.
func hpaPodRequests(pods []*corev1.Pod, res corev1.ResourceName) (map[string]int64, error) {
	out := map[string]int64{}
	for _, p := range pods {
		var sum int64
		for _, c := range p.Spec.Containers {
			q, ok := c.Resources.Requests[res]
			if !ok {
				return nil, fmt.Errorf("missing request for %s in container %s of Pod %s", res, c.Name, p.Name)
			}
			sum += q.MilliValue()
		}
		out[p.Name] = sum
	}
	return out, nil
}

// utilizationRatio is the pods' usage against their requests: the ratio
// to target (percent), the utilization, and the average usage.
func utilizationRatio(usage, requests map[string]int64, target int32) (float64, int32, int64, error) {
	var used, requested int64
	n := 0
	for name, v := range usage {
		r, ok := requests[name]
		if !ok {
			continue
		}
		used, requested, n = used+v, requested+r, n+1
	}
	if requested == 0 {
		return 0, 0, 0, errors.New("no metrics returned matched known pods")
	}
	util := int32(used * 100 / requested)
	return float64(util) / float64(target), util, used / int64(n), nil
}

// averageRatio is the pods' average usage against target.
func averageRatio(usage map[string]int64, target int64) (float64, int64) {
	var sum int64
	for _, v := range usage {
		sum += v
	}
	avg := sum / int64(len(usage))
	return float64(avg) / float64(target), avg
}

// utilizationReplicas is the replicas for a target utilization (percent
// of the requests) of res, the utilization and the average usage.
func utilizationReplicas(current, target int32, pods []*corev1.Pod, usage map[string]podUsage, res corev1.ResourceName, now time.Time) (int32, int32, int64, error) {
	if len(pods) == 0 {
		return 0, 0, 0, errNoPods
	}
	g := groupPods(pods, usage, res, now)
	m := countedUsage(usage, g, pods)
	if len(m) == 0 {
		return 0, 0, 0, errNoMetrics
	}
	requests, err := hpaPodRequests(pods, res)
	if err != nil {
		return 0, 0, 0, err
	}
	ratio, util, avg, err := utilizationRatio(m, requests, target)
	if err != nil {
		return 0, 0, 0, err
	}
	fallback := func(pod string) int64 { return requests[pod] * int64(max(100, target)) / 100 }
	replicas := damped(current, g, m, ratio, fallback, func(m map[string]int64) float64 {
		r, _, _, _ := utilizationRatio(m, requests, target)
		return r
	})
	return replicas, util, avg, nil
}

// averageValueReplicas is the replicas for a target average usage of res
// (in thousandths), and the average usage.
func averageValueReplicas(current int32, target int64, pods []*corev1.Pod, usage map[string]podUsage, res corev1.ResourceName, now time.Time) (int32, int64, error) {
	if len(pods) == 0 {
		return 0, 0, errNoPods
	}
	g := groupPods(pods, usage, res, now)
	m := countedUsage(usage, g, pods)
	if len(m) == 0 {
		return 0, 0, errNoMetrics
	}
	ratio, avg := averageRatio(m, target)
	replicas := damped(current, g, m, ratio, func(string) int64 { return target }, func(m map[string]int64) float64 {
		r, _ := averageRatio(m, target)
		return r
	})
	return replicas, avg, nil
}

// damped is the replica count for ratio over the ready pods, counting the
// pods without metrics as at their fallback on a scale down and as idle
// on a scale up, and the unready as idle on a scale up; a change that
// this reverses or makes too small doesn't happen.
func damped(current int32, g podGroups, m map[string]int64, ratio float64, fallback func(string) int64, ratioOf func(map[string]int64) float64) int32 {
	upWithUnready := len(g.unready) > 0 && ratio > 1
	if !upWithUnready && len(g.missing) == 0 {
		if math.Abs(1-ratio) <= hpaTolerance {
			return current
		}
		return int32(math.Ceil(ratio * float64(g.ready)))
	}
	for pod := range g.missing {
		switch {
		case ratio < 1:
			m[pod] = fallback(pod)
		case ratio > 1:
			m[pod] = 0
		}
	}
	if upWithUnready {
		for pod := range g.unready {
			m[pod] = 0
		}
	}
	next := ratioOf(m)
	if math.Abs(1-next) <= hpaTolerance || (ratio < 1 && next > 1) || (ratio > 1 && next < 1) {
		return current
	}
	n := int32(math.Ceil(next * float64(len(m))))
	if (next < 1 && n > current) || (next > 1 && n < current) {
		return current
	}
	return n
}
