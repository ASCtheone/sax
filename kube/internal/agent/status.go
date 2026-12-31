package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// containerID is a container's ID as the pod's status gives it.
func containerID(id string) string { return "sax://" + id }

// terminated is a finished run as a terminated state.
func terminated(st *ContainerState) *corev1.ContainerStateTerminated {
	reason := "Completed"
	switch {
	case st.OOMKilled:
		reason = "OOMKilled"
	case st.ExitCode != 0:
		reason = "Error"
	}
	msg := st.Message
	if msg == "" {
		msg = st.Error
	}
	return &corev1.ContainerStateTerminated{ExitCode: int32(st.ExitCode), Reason: reason, Message: msg,
		StartedAt: metav1.NewTime(st.StartedAt.Truncate(time.Second)), FinishedAt: metav1.NewTime(st.FinishedAt.Truncate(time.Second)),
		ContainerID: containerID(st.ID)}
}

// containerStatus is c's status from its run (nil: none yet).
func (w *worker) containerStatus(p *corev1.Pod, c *corev1.Container, r *run, init bool) corev1.ContainerStatus {
	cs := corev1.ContainerStatus{Name: c.Name, Image: c.Image}
	if r == nil {
		reason := "ContainerCreating"
		if len(p.Spec.InitContainers) > 0 && (init || !w.initsDone(p)) { // kubelet's default with init containers
			reason = "PodInitializing"
		}
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: reason}
		w.statusResources(&cs, c, nil)
		if wt, ok := w.waiting[c.Name]; ok {
			cs.State.Waiting = &wt
		}
		return cs
	}
	w.statusResources(&cs, c, r)
	cs.RestartCount = int32(r.attempt)
	cs.ContainerID, cs.ImageID = containerID(r.id), r.state.ImageID
	if r.previous != nil {
		cs.LastTerminationState.Terminated = terminated(r.previous)
	}
	switch {
	case r.state.Running:
		started := true
		cs.Started = &started
		cs.State.Running = &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(r.state.StartedAt.Truncate(time.Second))}
		cs.Ready = (!init || isSidecar(c)) && (r.probes == nil || (r.probes.started && r.probes.ready))
		if r.probes != nil && !r.probes.started {
			cs.Started = new(bool)
		}
	case r.state.Created:
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}
	case restarts(restartPolicy(p, c), r.state.ExitCode, init && !isSidecar(c)) && !w.terminal(p) && !w.failed:
		// it will run again, after its back-off
		cs.LastTerminationState.Terminated = terminated(&r.state)
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff",
			Message: fmt.Sprintf("back-off %s restarting failed container=%s pod=%s", w.a.backoffFor(r.attempt), c.Name, p.Name)}
		if wt, ok := w.waiting[c.Name]; ok {
			cs.State.Waiting = &wt
		}
	default:
		cs.State.Terminated = terminated(&r.state)
		cs.Ready = init && r.state.ExitCode == 0 // kubelet's: a finished init container is ready
	}
	return cs
}

// status is the pod's status now.
func (w *worker) status(p *corev1.Pod) corev1.PodStatus {
	ip := w.a.hostIP()
	w.hostNet = p.Spec.HostNetwork
	// the generation of the spec it reflects, as kubelet's
	st := corev1.PodStatus{QOSClass: p.Status.QOSClass, HostIP: ip, Conditions: nil, ObservedGeneration: p.Generation}
	if ip != "" {
		st.HostIPs = []corev1.HostIP{{IP: ip}}
	}
	start := metav1.NewTime(w.started.Truncate(time.Second))
	st.StartTime = &start
	st.Reason, st.Message = w.reason, w.message
	if w.terminal(p) && w.reason == "" {
		st.Reason, st.Message = p.Status.Reason, p.Status.Message // as it ended
	}
	if ip := w.podIP(); ip != "" {
		st.PodIP, st.PodIPs = ip, []corev1.PodIP{{IP: ip}}
	} else if w.terminal(p) || w.failed {
		st.PodIP, st.PodIPs = p.Status.PodIP, p.Status.PodIPs
	}
	for i := range p.Spec.InitContainers {
		c := &p.Spec.InitContainers[i]
		st.InitContainerStatuses = append(st.InitContainerStatuses, w.containerStatus(p, c, w.inits[c.Name], true))
	}
	for i := range p.Spec.Containers {
		c := &p.Spec.Containers[i]
		st.ContainerStatuses = append(st.ContainerStatuses, w.containerStatus(p, c, w.main[c.Name], false))
	}
	st.EphemeralContainerStatuses = w.ephemeralStatuses(p)
	st.Phase = w.phase(p, st.ContainerStatuses)
	sandboxUp := w.sandbox != nil && w.sandbox.state.Running
	for _, c := range p.Status.Conditions {
		if !kubeletCondition[c.Type] { // PodScheduled, readiness gates', others'
			st.Conditions = append(st.Conditions, c)
		}
	}
	for _, c := range podConditions(p, &st, sandboxUp) {
		cond := condition(p, c.Type, c.Status == corev1.ConditionTrue, w.a.now())
		cond.Reason, cond.Message, cond.ObservedGeneration = c.Reason, c.Message, p.Generation
		st.Conditions = append(st.Conditions, cond)
	}
	if !w.terminal(p) {
		for _, c := range w.resizeConditions(p) {
			cond := condition(p, c.Type, true, w.a.now())
			cond.Reason, cond.Message, cond.ObservedGeneration = c.Reason, c.Message, p.Generation
			st.Conditions = append(st.Conditions, cond)
		}
	}
	return st
}

// kubeletCondition are the pod conditions the agent owns.
var kubeletCondition = map[corev1.PodConditionType]bool{corev1.PodReadyToStartContainers: true,
	corev1.PodInitialized: true, corev1.ContainersReady: true, corev1.PodReady: true,
	corev1.PodResizePending: true, corev1.PodResizeInProgress: true}

// podConditions are the conditions the agent owns, with kubelet's reasons:
// the init containers not done, the containers not ready, a pod that
// has completed; Ready also waits for the pod's readiness gates.
func podConditions(p *corev1.Pod, st *corev1.PodStatus, sandboxUp bool) []corev1.PodCondition {
	done := st.Phase == corev1.PodSucceeded || st.Phase == corev1.PodFailed
	ready := corev1.PodCondition{Type: corev1.ContainersReady, Status: corev1.ConditionTrue}
	var unready []string
	for _, cs := range st.ContainerStatuses {
		if !cs.Ready {
			unready = append(unready, cs.Name)
		}
	}
	switch {
	case done:
		ready.Status, ready.Reason = corev1.ConditionFalse, "PodCompleted"
	case len(unready) > 0:
		ready.Status, ready.Reason = corev1.ConditionFalse, "ContainersNotReady"
		ready.Message = fmt.Sprintf("containers with unready status: [%s]", strings.Join(unready, " "))
	}
	init := corev1.PodCondition{Type: corev1.PodInitialized, Status: corev1.ConditionTrue}
	var incomplete []string
	for _, cs := range st.InitContainerStatuses {
		if cs.State.Running != nil && cs.Started != nil && *cs.Started && sidecarNamed(p, cs.Name) {
			continue // a sidecar that has started
		}
		if t := cs.State.Terminated; t == nil || t.ExitCode != 0 {
			incomplete = append(incomplete, cs.Name)
		}
	}
	switch {
	case len(incomplete) > 0 && !(done && st.Phase == corev1.PodSucceeded):
		init.Status, init.Reason = corev1.ConditionFalse, "ContainersNotInitialized"
		init.Message = fmt.Sprintf("containers with incomplete status: [%s]", strings.Join(incomplete, " "))
	case done && st.Phase == corev1.PodSucceeded:
		init.Reason = "PodCompleted"
	}
	podReady := ready
	podReady.Type = corev1.PodReady
	if gates := unreadyGates(p); podReady.Status == corev1.ConditionTrue && len(gates) > 0 {
		podReady.Status, podReady.Reason = corev1.ConditionFalse, "ReadinessGatesNotReady"
		podReady.Message = fmt.Sprintf("corresponding condition of pod readiness gate %s does not exist.", strings.Join(gates, ", "))
	}
	sandbox := corev1.PodCondition{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionFalse}
	if sandboxUp {
		sandbox.Status = corev1.ConditionTrue
	}
	return []corev1.PodCondition{sandbox, init, ready, podReady}
}

// unreadyGates are the pod's readiness gates whose conditions aren't
// True, quoted.
func unreadyGates(p *corev1.Pod) []string {
	var out []string
	for _, g := range p.Spec.ReadinessGates {
		ok := false
		for _, c := range p.Status.Conditions {
			if c.Type == g.ConditionType {
				ok = c.Status == corev1.ConditionTrue
			}
		}
		if !ok {
			out = append(out, fmt.Sprintf("%q", g.ConditionType))
		}
	}
	return out
}

// condition is a pod condition, keeping its transition time if its status
// didn't change.
func condition(p *corev1.Pod, t corev1.PodConditionType, ok bool, now time.Time) corev1.PodCondition {
	s := corev1.ConditionFalse
	if ok {
		s = corev1.ConditionTrue
	}
	for _, c := range p.Status.Conditions {
		if c.Type == t && c.Status == s {
			return c
		}
	}
	return corev1.PodCondition{Type: t, Status: s, LastTransitionTime: metav1.NewTime(now.Truncate(time.Second))}
}

// phase is the pod's phase: Pending until every container has run (and
// while an init container runs), Running while one runs or will run
// again, Succeeded or Failed when all have finished for good.
func (w *worker) phase(p *corev1.Pod, statuses []corev1.ContainerStatus) corev1.PodPhase {
	if w.failed {
		return corev1.PodFailed
	}
	if w.terminal(p) {
		return p.Status.Phase // it stays finished
	}
	running, succeeded, failed := 0, 0, 0
	for _, cs := range statuses {
		switch {
		case cs.State.Running != nil:
			running++
		case cs.State.Terminated != nil && cs.State.Terminated.ExitCode == 0:
			succeeded++
		case cs.State.Terminated != nil:
			failed++
		case cs.State.Waiting != nil && cs.LastTerminationState.Terminated != nil:
			running++ // between restarts
		default:
			return corev1.PodPending // never run yet
		}
	}
	switch {
	case running > 0:
		return corev1.PodRunning
	case failed > 0:
		return corev1.PodFailed
	case succeeded > 0:
		return corev1.PodSucceeded
	}
	return corev1.PodPending
}

// writeStatus writes the pod's status, if it changed.
func (w *worker) writeStatus(ctx context.Context, p *corev1.Pod) error {
	st := w.status(p)
	if apiequality.Semantic.DeepEqual(st, p.Status) {
		return nil
	}
	p = p.DeepCopy()
	p.Status = st
	_, err := w.a.client.CoreV1().Pods(p.Namespace).UpdateStatus(ctx, p, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return nil // the cache is behind: next time
	}
	return err
}
