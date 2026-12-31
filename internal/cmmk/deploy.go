package cmmk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/asc/sax/internal/kctl"
)

// projectKinds are the kinds a project has, as kubectl names them; down
// keeps the claims unless asked (as compose keeps volumes).
const (
	workloadKinds = "deployments,services,configmaps,secrets"
	claimKind     = "persistentvolumeclaims"
)

// Deployer puts a project on a cluster, in one namespace ("" for the
// kubeconfig's), and reports to Out.
type Deployer struct {
	Client    kctl.Client
	Namespace string
	Out       io.Writer
	Now       func() time.Time // nil: time.Now
}

// Manifest is the objects as one JSON List, which sax k apply reads.
func Manifest(objs []Object) ([]byte, error) {
	b, err := json.MarshalIndent(List{APIVersion: "v1", Kind: "List", Items: objs}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}
	return b, nil
}

// YAML is the objects as YAML documents, for sax cmm config --k.
func YAML(objs []Object) ([]byte, error) {
	var buf bytes.Buffer
	for i, o := range objs {
		b, err := json.Marshal(o)
		if err != nil {
			return nil, fmt.Errorf("encode %s %s: %w", o.Kind, o.Metadata.Name, err)
		}
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, err
		}
		if i > 0 {
			buf.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(doc); err != nil {
			return nil, fmt.Errorf("encode %s %s: %w", o.Kind, o.Metadata.Name, err)
		}
		enc.Close()
	}
	return buf.Bytes(), nil
}

// Up applies the project's objects. It refuses to take over an object of
// the same name that another project or tool made; with removeOrphans it
// deletes the project's objects the files no longer have (not claims).
func (d Deployer) Up(ctx context.Context, project string, res Result, removeOrphans bool) error {
	for _, n := range res.Notes {
		fmt.Fprintln(d.Out, "note:", n)
	}
	existing, err := d.Client.Get(ctx, workloadKinds+","+claimKind, kctl.Selector{Namespace: d.Namespace})
	if err != nil {
		return err
	}
	if err := checkOwners(project, res.Objects, existing); err != nil {
		return err
	}
	manifest, err := Manifest(res.Objects)
	if err != nil {
		return err
	}
	out, err := d.Client.Apply(ctx, manifest, d.Namespace)
	fmt.Fprint(d.Out, out)
	if err != nil {
		return err
	}
	if !removeOrphans {
		return nil
	}
	return d.removeOrphans(ctx, project, res.Objects, existing)
}

// key names an object by kind and name.
func key(kind, name string) string { return strings.ToLower(kind) + "/" + name }

// checkOwners refuses objects whose name another owner holds.
func checkOwners(project string, want []Object, existing []kctl.Object) error {
	owner := map[string]map[string]string{}
	for _, e := range existing {
		owner[key(e.Kind, e.Metadata.Name)] = e.Metadata.Labels
	}
	var clash []string
	for _, o := range want {
		l, ok := owner[key(o.Kind, o.Metadata.Name)]
		if ok && (l[LabelManagedBy] != ManagedBy || l[LabelProject] != project) {
			clash = append(clash, key(o.Kind, o.Metadata.Name))
		}
	}
	if len(clash) > 0 {
		return fmt.Errorf("%s already exist and are not project %s's; use another namespace (--namespace)", strings.Join(clash, ", "), project)
	}
	return nil
}

// removeOrphans deletes the project's workloads that are not in want.
func (d Deployer) removeOrphans(ctx context.Context, project string, want []Object, existing []kctl.Object) error {
	keep := map[string]bool{}
	for _, o := range want {
		keep[key(o.Kind, o.Metadata.Name)] = true
	}
	var refs []string
	for _, e := range existing {
		k := key(e.Kind, e.Metadata.Name)
		if e.Kind == "PersistentVolumeClaim" || keep[k] || !ours(e.Metadata.Labels, project) {
			continue
		}
		refs = append(refs, k)
	}
	sort.Strings(refs)
	out, err := d.Client.DeleteRefs(ctx, refs, d.Namespace)
	fmt.Fprint(d.Out, out)
	return err
}

func ours(l map[string]string, project string) bool {
	return l[LabelManagedBy] == ManagedBy && l[LabelProject] == project
}

// Down deletes the project's objects; with volumes, its claims too (and so
// the data on local-path volumes).
func (d Deployer) Down(ctx context.Context, project string, volumes bool) error {
	kinds := workloadKinds
	if volumes {
		kinds += "," + claimKind
	}
	out, err := d.Client.Delete(ctx, kinds, kctl.Selector{Namespace: d.Namespace, Labels: Selector(project)}, true)
	fmt.Fprint(d.Out, out)
	return err
}

// Pods are the project's pods, by service and name.
func (d Deployer) Pods(ctx context.Context, project string, services []string) ([]kctl.Pod, error) {
	sel := Selector(project)
	if len(services) > 0 {
		names := make([]string, len(services))
		for i, s := range services {
			names[i] = dnsName(s)
		}
		sel += "," + LabelService + " in (" + strings.Join(names, ",") + ")"
	}
	objs, err := d.Client.Get(ctx, "pods", kctl.Selector{Namespace: d.Namespace, Labels: sel})
	if err != nil {
		return nil, err
	}
	pods := make([]kctl.Pod, 0, len(objs))
	for _, o := range objs {
		var p kctl.Pod
		if err := o.Into(&p); err != nil {
			return nil, err
		}
		pods = append(pods, p)
	}
	sort.Slice(pods, func(i, j int) bool {
		si, sj := pods[i].Metadata.Labels[LabelService], pods[j].Metadata.Labels[LabelService]
		if si != sj {
			return si < sj
		}
		return pods[i].Metadata.Name < pods[j].Metadata.Name
	})
	return pods, nil
}

// Ps prints the project's pods as sax cmm ps prints containers; quiet
// prints their names only.
func (d Deployer) Ps(ctx context.Context, project string, services []string, quiet bool) error {
	pods, err := d.Pods(ctx, project, services)
	if err != nil {
		return err
	}
	if quiet {
		for _, p := range pods {
			fmt.Fprintln(d.Out, p.Metadata.Name)
		}
		return nil
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	tw := tabwriter.NewWriter(d.Out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSERVICE\tSTATUS\tREADY\tRESTARTS\tNODE\tAGE")
	for _, p := range pods {
		ready, total, restarts := readyCounts(p)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d\t%d\t%s\t%s\n", p.Metadata.Name, p.Metadata.Labels[LabelService], PodStatus(p),
			ready, total, restarts, orDash(p.Spec.NodeName), age(now().Sub(p.Metadata.CreationTimestamp)))
	}
	return tw.Flush()
}

// PodStatus is the pod's state as kubectl get pods shows it, roughly: a
// container's waiting or terminated reason, else the phase.
func PodStatus(p kctl.Pod) string {
	if p.Metadata.DeletionTimestamp != nil {
		return "Terminating"
	}
	for _, cs := range p.Statuses() {
		if w := cs.State.Waiting; w != nil && w.Reason != "" {
			return w.Reason
		}
		if t := cs.State.Terminated; t != nil && t.Reason != "" && p.Status.Phase != "Succeeded" {
			return t.Reason
		}
	}
	if p.Status.Reason != "" {
		return p.Status.Reason
	}
	return orDash(p.Status.Phase)
}

func readyCounts(p kctl.Pod) (ready, total, restarts int) {
	total = len(p.Spec.Containers)
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Ready {
			ready++
		}
		restarts += cs.RestartCount
	}
	return ready, total, restarts
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// age is d as kubectl shows ages: 45s, 12m, 3h, 2d.
func age(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
