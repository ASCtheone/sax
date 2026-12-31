package cmmonitor

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/asc/sax/internal/kctl"
)

// kubeTracker turns watch events of a sax k cluster into alerts, once per
// problem: an alert goes out when a problem appears, not again while it
// lasts. Its state outlives the watches' reconnects, so the list a new
// watch starts with does not alert again. Three watches and a timer use
// it, so it locks.
type kubeTracker struct {
	mu           sync.Mutex
	pendingAfter time.Duration
	notReady     map[string]bool      // nodes alerted NotReady
	active       map[string]bool      // pod problems alerted: kind|object|container
	oom          map[string]time.Time // the OOM kill alerted last, by object|container
	pending      map[string]kctl.Pod  // Pending pods, which the timer checks
	failedJobs   map[string]bool
}

func newKubeTracker(pendingAfter time.Duration) *kubeTracker {
	return &kubeTracker{pendingAfter: pendingAfter, notReady: map[string]bool{}, active: map[string]bool{},
		oom: map[string]time.Time{}, pending: map[string]kctl.Pod{}, failedJobs: map[string]bool{}}
}

// node handles a node's event: NotReady, and Ready again.
func (t *kubeTracker) node(e kctl.Event, now time.Time) []Alert {
	var n kctl.Node
	if e.Object.Into(&n) != nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	name := n.Metadata.Name
	if e.Type == "DELETED" {
		delete(t.notReady, name)
		return nil
	}
	if p, bad := kctl.NodeProblem(n); bad {
		if t.notReady[name] {
			return nil
		}
		t.notReady[name] = true
		return []Alert{kubeAlert(KindNodeNotReady, now, p, fmt.Sprintf("node %s is NotReady", name))}
	}
	if t.notReady[name] && n.Ready().Status == "True" {
		delete(t.notReady, name)
		return []Alert{kubeAlert(KindNodeReady, now, kctl.Problem{Object: "node/" + name}, fmt.Sprintf("node %s is Ready again", name))}
	}
	return nil
}

// pod handles a pod's event.
func (t *kubeTracker) pod(e kctl.Event, now time.Time) []Alert {
	var p kctl.Pod
	if e.Object.Into(&p) != nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ref := kctl.PodRef(p.Metadata)
	if e.Type == "DELETED" {
		t.forgetPod(ref)
		return nil
	}
	if p.Status.Phase == "Pending" {
		t.pending[ref] = p
	} else {
		delete(t.pending, ref)
	}
	return t.observePod(p, now)
}

// tick checks the Pending pods, which may pass the limit with no event.
func (t *kubeTracker) tick(now time.Time) []Alert {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Alert
	for _, p := range t.pending {
		out = append(out, t.observePod(p, now)...)
	}
	return out
}

// observePod alerts on the pod's new problems and forgets the ones gone,
// so a pod that crash-loops again alerts again. t.mu is held.
func (t *kubeTracker) observePod(p kctl.Pod, now time.Time) []Alert {
	ref := kctl.PodRef(p.Metadata)
	seen := map[string]bool{}
	var out []Alert
	for _, pr := range kctl.PodProblems(p, now, t.pendingAfter) {
		switch pr.Kind {
		case kctl.ProblemOOMKilled:
			if a, ok := t.oomAlert(p, pr, now); ok {
				out = append(out, a)
			}
		case kctl.ProblemCrashLoop, kctl.ProblemPending:
			k := pr.Kind + "|" + pr.Object + "|" + pr.Container
			seen[k] = true
			if !t.active[k] {
				t.active[k] = true
				out = append(out, podAlert(pr, now))
			}
		}
	}
	for k := range t.active {
		if strings.Contains(k, "|"+ref+"|") && !seen[k] {
			delete(t.active, k)
		}
	}
	return out
}

// oomAlert alerts once per OOM kill, told apart by when it ended.
func (t *kubeTracker) oomAlert(p kctl.Pod, pr kctl.Problem, now time.Time) (Alert, bool) {
	k := pr.Object + "|" + pr.Container
	var at time.Time
	for _, cs := range p.Statuses() {
		if cs.Name != pr.Container {
			continue
		}
		for _, term := range []*kctl.Terminated{cs.State.Terminated, cs.LastState.Terminated} {
			if term != nil && term.Reason == "OOMKilled" && term.FinishedAt.After(at) {
				at = term.FinishedAt
			}
		}
	}
	if last, ok := t.oom[k]; ok && !at.After(last) {
		return Alert{}, false
	}
	t.oom[k] = at
	return podAlert(pr, now), true
}

func (t *kubeTracker) forgetPod(ref string) {
	delete(t.pending, ref)
	for k := range t.active {
		if strings.Contains(k, "|"+ref+"|") {
			delete(t.active, k)
		}
	}
	for k := range t.oom {
		if strings.HasPrefix(k, ref+"|") {
			delete(t.oom, k)
		}
	}
}

// job handles a job's event: Failed, once.
func (t *kubeTracker) job(e kctl.Event, now time.Time) []Alert {
	var j kctl.Job
	if e.Object.Into(&j) != nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ref := j.Metadata.Namespace + "/" + j.Metadata.Name
	if e.Type == "DELETED" {
		delete(t.failedJobs, ref)
		return nil
	}
	p, failed := kctl.JobProblem(j)
	if !failed || t.failedJobs[ref] {
		return nil
	}
	t.failedJobs[ref] = true
	return []Alert{kubeAlert(KindJobFailed, now, p, fmt.Sprintf("job %s failed", ref))}
}

// podAlert is the alert for a pod's problem.
func podAlert(pr kctl.Problem, now time.Time) Alert {
	name := strings.TrimPrefix(pr.Object, "pod/")
	switch pr.Kind {
	case kctl.ProblemCrashLoop:
		return kubeAlert(KindCrashLoop, now, pr, fmt.Sprintf("pod %s: %s is in CrashLoopBackOff", name, pr.Container))
	case kctl.ProblemOOMKilled:
		return kubeAlert(KindPodOOM, now, pr, fmt.Sprintf("pod %s: %s was killed for memory", name, pr.Container))
	}
	return kubeAlert(KindPodPending, now, pr, fmt.Sprintf("pod %s is still Pending", name))
}

// kubeAlert is an alert about a cluster object.
func kubeAlert(k Kind, now time.Time, pr kctl.Problem, title string) Alert {
	a := newAlert(k, now, title, problemText(pr))
	a.Object, a.Container = pr.Object, pr.Container
	return a
}

func problemText(pr kctl.Problem) string {
	parts := []string{}
	for _, s := range []string{pr.Reason, pr.Message} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return pr.Object
	}
	return pr.Object + ": " + strings.Join(parts, ": ")
}
