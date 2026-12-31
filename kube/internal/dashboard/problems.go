package dashboard

import (
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// Problem kinds: the same checks as the root module's kctl (k_status and
// the monitor), on client-go's types.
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

func podProblems(p *corev1.Pod, now time.Time, pendingAfter time.Duration) []Problem {
	ref := "pod/" + p.Namespace + "/" + p.Name
	var out []Problem
	statuses := append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
	for _, cs := range statuses {
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case "CrashLoopBackOff":
				out = append(out, Problem{Kind: ProblemCrashLoop, Object: ref, Container: cs.Name, Reason: w.Reason,
					Message: fmt.Sprintf("restarted %d times; %s", cs.RestartCount, w.Message)})
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName":
				out = append(out, Problem{Kind: ProblemImagePull, Object: ref, Container: cs.Name, Reason: w.Reason, Message: w.Message})
			}
		}
		for _, t := range []*corev1.ContainerStateTerminated{cs.State.Terminated, cs.LastTerminationState.Terminated} {
			if t != nil && t.Reason == "OOMKilled" {
				out = append(out, Problem{Kind: ProblemOOMKilled, Object: ref, Container: cs.Name, Reason: t.Reason,
					Message: fmt.Sprintf("exit code %d at %s", t.ExitCode, t.FinishedAt.UTC().Format(time.RFC3339))})
				break
			}
		}
	}
	if len(out) == 0 { // a container's problem already says why it is pending
		if pr, ok := pendingProblem(p, ref, now, pendingAfter); ok {
			out = append(out, pr)
		}
	}
	return out
}

func pendingProblem(p *corev1.Pod, ref string, now time.Time, after time.Duration) (Problem, bool) {
	if p.Status.Phase != corev1.PodPending || p.DeletionTimestamp != nil || p.CreationTimestamp.IsZero() {
		return Problem{}, false
	}
	age := now.Sub(p.CreationTimestamp.Time)
	if age < after {
		return Problem{}, false
	}
	pr := Problem{Kind: ProblemPending, Object: ref, Reason: p.Status.Reason,
		Message: fmt.Sprintf("pending for %s", age.Round(time.Second))}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			pr.Reason, pr.Message = c.Reason, pr.Message+": "+c.Message
		}
	}
	return pr, true
}

func nodeProblem(n *corev1.Node) (Problem, bool) {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue {
			return Problem{Kind: ProblemNodeNotReady, Object: "node/" + n.Name, Reason: c.Reason, Message: c.Message}, true
		}
	}
	return Problem{}, false
}

func jobProblem(j *batchv1.Job) (Problem, bool) {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return Problem{Kind: ProblemJobFailed, Object: "job/" + j.Namespace + "/" + j.Name, Reason: c.Reason, Message: c.Message}, true
		}
	}
	return Problem{}, false
}
