package kctl

import (
	"fmt"
	"time"
)

// Problem kinds: what the monitor alerts on and k_status reports.
const (
	ProblemCrashLoop    = "CrashLoopBackOff"
	ProblemOOMKilled    = "OOMKilled"
	ProblemPending      = "Pending"
	ProblemImagePull    = "ImagePull"
	ProblemNodeNotReady = "NodeNotReady"
	ProblemJobFailed    = "JobFailed"
)

// Problem is something wrong with a pod, node or job.
type Problem struct {
	Kind      string `json:"kind"`
	Object    string `json:"object"` // pod/NS/NAME, node/NAME, job/NS/NAME
	Container string `json:"container,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
}

// PodRef names a pod in problems and alerts.
func PodRef(m Meta) string { return "pod/" + m.Namespace + "/" + m.Name }

// PodProblems are a pod's problems at now: containers in a crash loop or
// killed for memory, images that fail to pull, and a pod Pending for
// longer than pendingAfter (0: never).
func PodProblems(p Pod, now time.Time, pendingAfter time.Duration) []Problem {
	ref := PodRef(p.Metadata)
	var out []Problem
	for _, cs := range p.Statuses() {
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case "CrashLoopBackOff":
				out = append(out, Problem{Kind: ProblemCrashLoop, Object: ref, Container: cs.Name, Reason: w.Reason,
					Message: fmt.Sprintf("restarted %d times; %s", cs.RestartCount, w.Message)})
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName":
				out = append(out, Problem{Kind: ProblemImagePull, Object: ref, Container: cs.Name, Reason: w.Reason, Message: w.Message})
			}
		}
		if t := oomKilled(cs); t != nil {
			out = append(out, Problem{Kind: ProblemOOMKilled, Object: ref, Container: cs.Name, Reason: t.Reason,
				Message: fmt.Sprintf("exit code %d at %s", t.ExitCode, t.FinishedAt.UTC().Format(time.RFC3339))})
		}
	}
	if pr, ok := pendingProblem(p, now, pendingAfter); ok && len(out) == 0 { // the container's problem says why
		out = append(out, pr)
	}
	return out
}

// oomKilled is the container's last (or current) end when the kernel
// killed it for memory.
func oomKilled(cs ContainerStatus) *Terminated {
	for _, t := range []*Terminated{cs.State.Terminated, cs.LastState.Terminated} {
		if t != nil && t.Reason == "OOMKilled" {
			return t
		}
	}
	return nil
}

// pendingProblem is a pod Pending for longer than after, with why: the
// scheduler's reason when it could not place it.
func pendingProblem(p Pod, now time.Time, after time.Duration) (Problem, bool) {
	if after <= 0 || p.Status.Phase != "Pending" || p.Metadata.DeletionTimestamp != nil {
		return Problem{}, false
	}
	age := now.Sub(p.Metadata.CreationTimestamp)
	if p.Metadata.CreationTimestamp.IsZero() || age < after {
		return Problem{}, false
	}
	pr := Problem{Kind: ProblemPending, Object: PodRef(p.Metadata), Reason: p.Status.Reason,
		Message: fmt.Sprintf("pending for %s", age.Round(time.Second))}
	if c, ok := p.Condition("PodScheduled"); ok && c.Status == "False" {
		pr.Reason, pr.Message = c.Reason, pr.Message+": "+c.Message
	}
	return pr, true
}

// NodeProblem is a node that is not Ready.
func NodeProblem(n Node) (Problem, bool) {
	c := n.Ready()
	if c.Status == "True" || c.Status == "" {
		return Problem{}, false
	}
	return Problem{Kind: ProblemNodeNotReady, Object: "node/" + n.Metadata.Name, Reason: c.Reason, Message: c.Message}, true
}

// JobProblem is a job that failed.
func JobProblem(j Job) (Problem, bool) {
	c, ok := j.Failed()
	if !ok {
		return Problem{}, false
	}
	return Problem{Kind: ProblemJobFailed, Object: "job/" + j.Metadata.Namespace + "/" + j.Metadata.Name,
		Reason: c.Reason, Message: c.Message}, true
}
