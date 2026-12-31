package kctl

import "time"

// The parts of pods, nodes and jobs sax reads, with Kubernetes' JSON
// names. Fields sax does not use are left out.

// Condition is a status condition.
type Condition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason,omitempty"`
	Message            string    `json:"message,omitempty"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

// ContainerState is one of waiting, running or terminated.
type ContainerState struct {
	Waiting *struct {
		Reason  string `json:"reason,omitempty"`
		Message string `json:"message,omitempty"`
	} `json:"waiting,omitempty"`
	Running *struct {
		StartedAt time.Time `json:"startedAt"`
	} `json:"running,omitempty"`
	Terminated *Terminated `json:"terminated,omitempty"`
}

// Terminated is how a container ended.
type Terminated struct {
	ExitCode   int       `json:"exitCode"`
	Reason     string    `json:"reason,omitempty"`
	Message    string    `json:"message,omitempty"`
	FinishedAt time.Time `json:"finishedAt"`
}

// ContainerStatus is a container's state in a pod.
type ContainerStatus struct {
	Name         string         `json:"name"`
	Ready        bool           `json:"ready"`
	RestartCount int            `json:"restartCount"`
	State        ContainerState `json:"state"`
	LastState    ContainerState `json:"lastTerminationState"`
}

// Pod is a pod.
type Pod struct {
	Metadata Meta `json:"metadata"`
	Spec     struct {
		NodeName   string `json:"nodeName,omitempty"`
		Containers []struct {
			Name string `json:"name"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase             string            `json:"phase,omitempty"`
		Reason            string            `json:"reason,omitempty"`
		Message           string            `json:"message,omitempty"`
		Conditions        []Condition       `json:"conditions,omitempty"`
		ContainerStatuses []ContainerStatus `json:"containerStatuses,omitempty"`
		InitStatuses      []ContainerStatus `json:"initContainerStatuses,omitempty"`
	} `json:"status"`
}

// Statuses are the pod's init and app containers' statuses.
func (p Pod) Statuses() []ContainerStatus {
	return append(append([]ContainerStatus{}, p.Status.InitStatuses...), p.Status.ContainerStatuses...)
}

// Condition is the pod's condition of type t, if any.
func (p Pod) Condition(t string) (Condition, bool) { return find(p.Status.Conditions, t) }

// Node is a node.
type Node struct {
	Metadata Meta `json:"metadata"`
	Spec     struct {
		Unschedulable bool `json:"unschedulable,omitempty"`
	} `json:"spec"`
	Status struct {
		Conditions []Condition `json:"conditions,omitempty"`
	} `json:"status"`
}

// Ready reports the node's Ready condition: "True", "False" or "Unknown"
// ("" before the node reported).
func (n Node) Ready() Condition {
	c, _ := find(n.Status.Conditions, "Ready")
	return c
}

// Job is a batch/v1 Job.
type Job struct {
	Metadata Meta `json:"metadata"`
	Status   struct {
		Conditions []Condition `json:"conditions,omitempty"`
		Active     int         `json:"active,omitempty"`
		Succeeded  int         `json:"succeeded,omitempty"`
		Failed     int         `json:"failed,omitempty"`
	} `json:"status"`
}

// Failed is the job's Failed condition when it is true.
func (j Job) Failed() (Condition, bool) {
	c, ok := find(j.Status.Conditions, "Failed")
	return c, ok && c.Status == "True"
}

func find(cs []Condition, t string) (Condition, bool) {
	for _, c := range cs {
		if c.Type == t {
			return c, true
		}
	}
	return Condition{}, false
}
