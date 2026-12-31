package mcp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/asc/sax/internal/kctl"
)

// The k_* tools drive a sax k cluster through sax k (the k module's
// kubectl), with the cluster's public API only. Lists and output are
// bounded, never streamed.
const (
	maxKItems         = 200
	defaultPendingFor = 5 * time.Minute // k_status: a pod Pending longer is a problem
)

// kRunner runs sax k for the k_* tools; tests swap in a fake.
var kRunner kctl.Runner = kctl.Default()

// kClient is the client for the call's kubeconfig and context.
func kClient(a toolArgs) kctl.Client {
	return kctl.Client{Runner: kRunner, Target: kctl.Target{Kubeconfig: a.str("kubeconfig"), Context: a.str("context")}}
}

// kProps builds a k_* tool's properties: the target's, plus kv.
func kProps(kv ...interface{}) map[string]interface{} {
	out := map[string]interface{}{
		"kubeconfig": stringProp("Kubeconfig file (default: what sax k uses: $KUBECONFIG, ~/.kube/config, then this machine's admin kubeconfig)"),
		"context":    stringProp("Context in the kubeconfig (default: its current one)"),
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

var (
	kNamespaceProp = stringProp("Namespace (default: the kubeconfig's)")
	kSelectorProp  = stringProp("Label selector, e.g. app=web,tier!=db")
)

// kSelector reads namespace, all_namespaces, name, selector and
// field_selector.
func kSelector(a toolArgs) kctl.Selector {
	return kctl.Selector{Namespace: a.str("namespace"), AllNamespaces: a.boolean("all_namespaces"), Name: a.str("name"),
		Labels: a.str("selector"), Fields: a.str("field_selector")}
}

// kGetResult is k_get's answer.
type kGetResult struct {
	Count     int            `json:"count"`
	Items     []kctl.Object  `json:"items"`
	Truncated bool           `json:"truncated,omitempty"`
	Summary   []kObjectBrief `json:"summary,omitempty"`
}

// kObjectBrief is one line per object, for a quick read.
type kObjectBrief struct {
	Ref    string `json:"ref"`
	Status string `json:"status,omitempty"`
}

func kGet(ctx context.Context, a toolArgs) (any, error) {
	objs, err := kClient(a).Get(ctx, a.str("kind"), kSelector(a))
	if err != nil {
		return nil, err
	}
	res := kGetResult{Count: len(objs), Items: objs}
	if len(objs) > maxKItems {
		res.Items, res.Truncated = objs[:maxKItems], true
	}
	if a.boolean("brief") {
		res.Summary, res.Items = brief(res.Items), nil
	}
	return res, nil
}

// brief is a ref per object, with a pod's status.
func brief(objs []kctl.Object) []kObjectBrief {
	out := make([]kObjectBrief, 0, len(objs))
	for _, o := range objs {
		b := kObjectBrief{Ref: o.Ref()}
		var p kctl.Pod
		if o.Kind == "Pod" && o.Into(&p) == nil {
			b.Status = p.Status.Phase
		}
		out = append(out, b)
	}
	return out
}

// kOutput is the answer of the tools that change the cluster.
type kOutput struct {
	Output string `json:"output"`
}

func kApply(ctx context.Context, a toolArgs) (any, error) {
	out, err := kClient(a).Apply(ctx, []byte(a.str("manifest")), a.str("namespace"))
	if err != nil {
		return nil, err
	}
	return kOutput{Output: out}, nil
}

func kDelete(ctx context.Context, a toolArgs) (any, error) {
	s := kSelector(a)
	if s.Name == "" && s.Labels == "" {
		return nil, errors.New("give name or selector")
	}
	out, err := kClient(a).Delete(ctx, a.str("kind"), s, a.boolOr("wait", true))
	if err != nil {
		return nil, err
	}
	return kOutput{Output: out}, nil
}

// kLogsResult is k_logs' answer.
type kLogsResult struct {
	Pod       string `json:"pod"`
	Lines     int    `json:"lines"`
	Logs      string `json:"logs"`
	Truncated bool   `json:"truncated,omitempty"`
}

func kLogs(ctx context.Context, a toolArgs) (any, error) {
	args := []string{"logs", a.str("pod"), "--tail", strconv.Itoa(a.lines())}
	args = append(args, kPodFlags(a)...)
	if a.boolean("previous") {
		args = append(args, "--previous")
	}
	if a.boolean("timestamps") {
		args = append(args, "--timestamps")
	}
	buf := newBoundedBuffer()
	if err := kClient(a).Run(ctx, args, nil, buf); err != nil {
		return nil, err
	}
	return kLogsResult{Pod: a.str("pod"), Lines: a.lines(), Logs: buf.String(), Truncated: buf.Truncated()}, nil
}

// kPodFlags are a pod command's namespace and container flags.
func kPodFlags(a toolArgs) []string {
	var out []string
	if ns := a.str("namespace"); ns != "" {
		out = append(out, "--namespace", ns)
	}
	if c := a.str("container"); c != "" {
		out = append(out, "--container", c)
	}
	return out
}

// kExecResult is k_exec's answer.
type kExecResult struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
}

func kExec(ctx context.Context, a toolArgs) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, a.waitSeconds())
	defer cancel()
	args := append(append([]string{"exec", a.str("pod")}, kPodFlags(a)...), "--")
	args = append(append(args, a.strs("cmd")...), kClient(a).Target.Flags()...)
	stdout, stderr := newBoundedBuffer(), newBoundedBuffer()
	err := kRunner.Run(ctx, args, nil, stdout, stderr)
	res := kExecResult{Stdout: stdout.String(), Stderr: stderr.String(), Truncated: stdout.Truncated() || stderr.Truncated()}
	var exit interface{ ExitCode() int }
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, fmt.Errorf("timed out after %s\n%s", a.waitSeconds(), res.Stderr)
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		res.ExitCode = exit.ExitCode()
	default:
		return nil, fmt.Errorf("sax k exec: %v\n%s", err, res.Stderr)
	}
	return res, nil
}

// kNodeInfo is a node as k_status reports it.
type kNodeInfo struct {
	Name          string `json:"name"`
	Ready         string `json:"ready"`
	Reason        string `json:"reason,omitempty"`
	Unschedulable bool   `json:"unschedulable,omitempty"`
}

// kStatusResult is k_status' answer.
type kStatusResult struct {
	Nodes    []kNodeInfo    `json:"nodes"`
	Pods     map[string]int `json:"pods"` // by phase
	Problems []kctl.Problem `json:"problems"`
}

func kStatus(ctx context.Context, a toolArgs) (any, error) {
	c := kClient(a)
	scope := kctl.Selector{AllNamespaces: true}
	if ns := a.str("namespace"); ns != "" {
		scope = kctl.Selector{Namespace: ns}
	}
	res := kStatusResult{Pods: map[string]int{}, Problems: []kctl.Problem{}}
	if err := kStatusNodes(ctx, c, &res); err != nil {
		return nil, err
	}
	pending := time.Duration(a.integer("pending_minutes", int(defaultPendingFor/time.Minute))) * time.Minute
	if err := kStatusPods(ctx, c, scope, pending, &res); err != nil {
		return nil, err
	}
	if err := kStatusJobs(ctx, c, scope, &res); err != nil {
		return nil, err
	}
	sort.Slice(res.Problems, func(i, j int) bool { return res.Problems[i].Object < res.Problems[j].Object })
	return res, nil
}

func kStatusNodes(ctx context.Context, c kctl.Client, res *kStatusResult) error {
	return each(ctx, c, "nodes", kctl.Selector{}, func(n kctl.Node) {
		ready := n.Ready()
		res.Nodes = append(res.Nodes, kNodeInfo{Name: n.Metadata.Name, Ready: orUnknown(ready.Status), Reason: ready.Reason,
			Unschedulable: n.Spec.Unschedulable})
		if p, ok := kctl.NodeProblem(n); ok {
			res.Problems = append(res.Problems, p)
		}
	})
}

func kStatusPods(ctx context.Context, c kctl.Client, scope kctl.Selector, pending time.Duration, res *kStatusResult) error {
	now := time.Now()
	return each(ctx, c, "pods", scope, func(p kctl.Pod) {
		res.Pods[orUnknown(p.Status.Phase)]++
		res.Problems = append(res.Problems, kctl.PodProblems(p, now, pending)...)
	})
}

func kStatusJobs(ctx context.Context, c kctl.Client, scope kctl.Selector, res *kStatusResult) error {
	return each(ctx, c, "jobs", scope, func(j kctl.Job) {
		if p, ok := kctl.JobProblem(j); ok {
			res.Problems = append(res.Problems, p)
		}
	})
}

// each decodes every object of resource into a T and calls fn.
func each[T any](ctx context.Context, c kctl.Client, resource string, s kctl.Selector, fn func(T)) error {
	objs, err := c.Get(ctx, resource, s)
	if err != nil {
		return err
	}
	for _, o := range objs {
		var v T
		if err := o.Into(&v); err != nil {
			return err
		}
		fn(v)
	}
	return nil
}

func orUnknown(s string) string {
	if s == "" {
		return "Unknown"
	}
	return s
}

var kTools = []cmTool{
	{name: "k_get", desc: "Get objects from a sax k cluster (sax k get -o json): a kind (pods, deploy, svc, nodes, deploy,svc, ...) " +
		fmt.Sprintf("with a name, or a label/field selector. Returns at most %d objects; brief gives refs and pod phases only.", maxKItems),
		props: kProps("kind", stringProp("Resource kind(s), as kubectl takes them"), "name", stringProp("Object name"),
			"namespace", kNamespaceProp, "all_namespaces", boolProp("Every namespace"), "selector", kSelectorProp,
			"field_selector", stringProp("Field selector, e.g. status.phase=Running"), "brief", boolProp("Refs and pod phases only")),
		required: []string{"kind"}, run: kGet},
	{name: "k_apply", desc: "Apply a manifest (YAML or JSON, one or more objects) to a sax k cluster (sax k apply -f -); returns sax k's output.",
		props: kProps("manifest", stringProp("The manifest"), "namespace", kNamespaceProp), required: []string{"manifest"},
		timeout: longCMTimeout, run: kApply},
	{name: "k_delete", desc: "Delete objects from a sax k cluster by name or label selector (missing ones are not an error).",
		props: kProps("kind", stringProp("Resource kind(s)"), "name", stringProp("Object name"), "selector", kSelectorProp,
			"namespace", kNamespaceProp, "wait", boolProp("Wait until they are gone (default true)")),
		required: []string{"kind"}, timeout: longCMTimeout, run: kDelete},
	{name: "k_logs", desc: fmt.Sprintf("The last lines of a pod's logs (default %d, max %d). Not a stream. pod may be deploy/NAME too.",
		defaultLogLines, maxLogLines),
		props: kProps("pod", stringProp("Pod name (or deploy/NAME, job/NAME)"), "namespace", kNamespaceProp,
			"container", stringProp("Container (default: the pod's first or only)"), "lines", intProp("Lines"),
			"previous", boolProp("The previous (crashed) container's logs"), "timestamps", boolProp("Show timestamps")),
		required: []string{"pod"}, run: kLogs},
	{name: "k_exec", desc: "Run a command in a pod's container (no TTY) and return exit_code, stdout and stderr (bounded).",
		props: kProps("pod", stringProp("Pod name"), "cmd", arrayProp("Command and arguments"), "namespace", kNamespaceProp,
			"container", stringProp("Container"), "timeout", intProp(fmt.Sprintf("Seconds (default %d, max %d)", defaultRunWait, maxRunWait))),
		required: []string{"pod", "cmd"}, timeout: (maxRunWait + 60) * time.Second, run: kExec},
	{name: "k_status", desc: "A sax k cluster's health: nodes and whether they are Ready, pods by phase, and problems " +
		"(NotReady nodes, CrashLoopBackOff, OOMKilled, image pull errors, pods Pending too long, failed Jobs).",
		props: kProps("namespace", stringProp("Only this namespace's pods and jobs (default: all)"),
			"pending_minutes", intProp(fmt.Sprintf("Minutes Pending before a pod is a problem (default %d)", int(defaultPendingFor/time.Minute)))),
		run: kStatus},
}

// registerK registers the k_* tools.
func registerK(s *Server) { registerCMTools(s, kTools) }
