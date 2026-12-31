package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	kubectl "k8s.io/kubectl/pkg/cmd"
	cmdutil "k8s.io/kubectl/pkg/cmd/util"

	"github.com/asc/sax/kube/internal/failover"
)

// kubectlVerbs are kubectl's commands sax k runs as its own: sax k get
// pods is kubectl get pods. sax k kubectl … is any of kubectl's.
var kubectlVerbs = map[string]bool{
	"get": true, "apply": true, "delete": true, "describe": true, "logs": true, "exec": true, "scale": true,
	"rollout": true, "create": true, "edit": true, "label": true, "annotate": true, "patch": true, "expose": true,
	"run": true, "set": true, "wait": true, "port-forward": true, "cp": true, "explain": true, "api-resources": true,
	"api-versions": true, "cluster-info": true, "attach": true, "diff": true, "replace": true, "cordon": true,
	"uncordon": true, "drain": true, "taint": true, "events": true, "top": true, "autoscale": true,
}

// kubectlExit is how a kubectl command that fails ends, in place of
// exiting the process.
type kubectlExit struct{ code int }

// runKubectl runs kubectl with args, with this machine's admin
// kubeconfig when none is given or found.
func runKubectl(ctx context.Context, args []string, e Env) (code int) {
	flags := genericclioptions.NewConfigFlags(true).WithDeprecatedPasswordFlag().WithDiscoveryBurst(300).WithDiscoveryQPS(50.0)
	if kc := defaultKubeconfig(e); kc != "" {
		flags.KubeConfig = &kc
		// this machine's control plane: on to another server if it fails
		list := filepath.Join(e.DataDir, failover.File)
		flags.WrapConfigFn = func(c *rest.Config) *rest.Config {
			if hp, err := failover.HostPort(c.Host); err == nil {
				failover.Configure(c, failover.New(list, hp))
			}
			return c
		}
	}
	cmdutil.BehaviorOnFatal(func(msg string, c int) {
		if msg != "" {
			if msg[len(msg)-1] != '\n' {
				msg += "\n"
			}
			fmt.Fprint(e.ErrOut, msg)
		}
		panic(kubectlExit{c})
	})
	defer cmdutil.DefaultBehaviorOnFatal()
	defer func() {
		if r := recover(); r != nil {
			x, ok := r.(kubectlExit)
			if !ok {
				panic(r)
			}
			code = x.code
		}
	}()
	cmd := kubectl.NewKubectlCommand(kubectl.KubectlOptions{
		Arguments:   append([]string{"kubectl"}, args...),
		ConfigFlags: flags,
		IOStreams:   genericiooptions.IOStreams{In: os.Stdin, Out: e.Out, ErrOut: e.ErrOut},
	})
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(e.ErrOut, "error:", err)
		return 1
	}
	return 0
}

// defaultKubeconfig is this machine's admin kubeconfig when kubectl would
// find none: no --kubeconfig, $KUBECONFIG or ~/.kube/config. "" leaves
// kubectl to its own.
func defaultKubeconfig(e Env) string {
	if e.Getenv(clientcmd.RecommendedConfigPathEnvVar) != "" {
		return ""
	}
	if home := e.Getenv("HOME"); home != "" && fileExists(filepath.Join(home, clientcmd.RecommendedHomeDir, clientcmd.RecommendedFileName)) {
		return ""
	}
	for _, f := range []string{kubeconfigFile, nodeKubeconfigFile} {
		if p := filepath.Join(e.DataDir, f); fileExists(p) {
			return p
		}
	}
	return ""
}
