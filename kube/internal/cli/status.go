package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/agent"
	"github.com/asc/sax/kube/internal/join"
)

func tokenCmd(args []string, e Env) error {
	if len(args) == 0 {
		return usageError{errors.New("token create [--ttl 24h] [--control-plane] | list | delete ID")}
	}
	tokens := join.NewTokens(e.DataDir)
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("token create", flag.ContinueOnError)
		ttl := fs.Duration("ttl", join.DefaultTokenTTL, "")
		controlPlane := fs.Bool("control-plane", false, "")
		if err := parse(fs, args[1:]); err != nil {
			return err
		}
		conf, err := clientcmd.LoadFromFile(filepath.Join(e.DataDir, kubeconfigFile))
		if err != nil {
			return fmt.Errorf("on the control plane's machine, as root: %w", err)
		}
		ctx, ok := conf.Contexts[conf.CurrentContext]
		if !ok || conf.Clusters[ctx.Cluster] == nil {
			return errors.New("the admin kubeconfig has no cluster")
		}
		cmd, err := joinCommand(e, conf.Clusters[ctx.Cluster].Server, *ttl, *controlPlane)
		if err != nil {
			return err
		}
		fmt.Fprintln(e.Out, cmd)
		return nil
	case "list":
		if err := parse(flag.NewFlagSet("token list", flag.ContinueOnError), args[1:]); err != nil {
			return err
		}
		recs, err := tokens.List()
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(e.Out, 0, 8, 3, ' ', 0)
		fmt.Fprintln(tw, "ID\tEXPIRES\tJOINS")
		for _, r := range recs {
			kind := "nodes"
			if r.ControlPlane {
				kind = "nodes, control plane"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", r.ID, r.Expires.Local().Format(time.RFC3339), kind)
		}
		return tw.Flush()
	case "delete":
		if len(args) != 2 {
			return usageError{errors.New("token delete ID")}
		}
		ok, err := tokens.Delete(strings.SplitN(args[1], ".", 2)[0])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no token %s", args[1])
		}
		return nil
	}
	return usageError{fmt.Errorf("token %q: create, list or delete", args[0])}
}

// statusKubeconfig is the kubeconfig status uses: --kubeconfig's, else
// $KUBECONFIG's, else this machine's admin's or node's.
func statusKubeconfig(flagValue string, e Env) string {
	if flagValue != "" {
		return flagValue
	}
	if v := e.Getenv("KUBECONFIG"); v != "" {
		return v
	}
	for _, f := range []string{kubeconfigFile, nodeKubeconfigFile} {
		if p := filepath.Join(e.DataDir, f); fileExists(p) {
			return p
		}
	}
	return filepath.Join(e.DataDir, kubeconfigFile)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func statusCmd(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	kcFlag := fs.String("kubeconfig", "", "")
	if err := parse(fs, args); err != nil {
		return err
	}
	if e.Host != nil {
		var units []string
		for _, u := range []string{serverUnit, agentUnit} {
			if e.Host.installed(u) {
				units = append(units, u+" "+e.Host.UnitState(ctx, u))
			}
		}
		if len(units) > 0 {
			fmt.Fprintf(e.Out, "here:    %s\n", strings.Join(units, ", "))
		}
	}
	kc := statusKubeconfig(*kcFlag, e)
	conf, err := clientcmd.BuildConfigFromFlags("", kc)
	if err != nil {
		return fmt.Errorf("not in a cluster here (sax k init or join), or no kubeconfig: %w", err)
	}
	conf.Timeout = 10 * time.Second
	client, err := kubernetes.NewForConfig(conf)
	if err != nil {
		return err
	}
	v, err := client.Discovery().ServerVersion()
	if err != nil {
		return fmt.Errorf("the server %s: %w", conf.Host, err)
	}
	fmt.Fprintf(e.Out, "server:  %s (%s)\n", conf.Host, v.GitVersion)
	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	pods, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	perNode := map[string]int{}
	for _, p := range pods.Items {
		if p.Spec.NodeName != "" && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			perNode[p.Spec.NodeName]++
		}
	}
	sort.Slice(nodes.Items, func(i, j int) bool { return nodes.Items[i].Name < nodes.Items[j].Name })
	ready := 0
	tw := tabwriter.NewWriter(e.Out, 0, 8, 3, ' ', 0)
	fmt.Fprintln(tw, "\nNODE\tSTATUS\tADDRESS\tPOD CIDR\tPODS\tMICRO-VMS\tAGE")
	for _, n := range nodes.Items {
		st := nodeStatus(&n)
		if st == "Ready" {
			ready++
		}
		vms := "no"
		if q, ok := n.Status.Allocatable[agent.MicroVMResource]; ok && !q.IsZero() {
			vms = q.String()
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", n.Name, st, nodeAddress(&n), orNone(n.Spec.PodCIDR), perNode[n.Name], vms,
			duration.HumanDuration(time.Since(n.CreationTimestamp.Time)))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "\n%d of %d nodes ready, %d pods\n", ready, len(nodes.Items), len(pods.Items))
	return nil
}

func nodeStatus(n *corev1.Node) string {
	st := "NotReady"
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			st = "Ready"
		}
	}
	if n.Spec.Unschedulable {
		st += ",SchedulingDisabled"
	}
	return st
}

func nodeAddress(n *corev1.Node) string {
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return "<none>"
}

func orNone(s string) string {
	if s == "" {
		return "<none>"
	}
	return s
}
