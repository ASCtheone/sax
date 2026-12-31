//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"text/tabwriter"

	"github.com/asc/sax/internal/kctl"
	"github.com/asc/sax/internal/server"
)

const kviewUsage = `usage: sax kview [-n NAMESPACE | -A] [-l SELECTOR] [--exec [-c CONTAINER] [--shell SH]]
                 [--kubeconfig FILE] [--context NAME] [--name SESSION] [-a|-d]

A sax session with one tab per pod of a sax k cluster: each tab follows
the pod's logs (sax k logs -f, every container), or with --exec opens a
shell in it (sax k exec -it). Running it again adds tabs for new pods and
leaves open ones alone. The session is k-<namespace>[-<selector>] unless
--name says; reattach with sax -a NAME.`

// kviewRunner runs sax k to list pods for sax kview; tests swap in a fake.
var kviewRunner kctl.Runner = kctl.Default()

// kviewOptions are sax kview's flags.
type kviewOptions struct {
	target    kctl.Target
	scope     kctl.Selector
	exec      bool
	container string
	shell     string
	name      string
}

func doKView(args []string) {
	os.Exit(runKView(args, os.Stdout, os.Stderr))
}

func runKView(args []string, out, errOut io.Writer) int {
	if (len(args) > 0 && args[0] == "help") || containsFlag(args, "-h") || containsFlag(args, "--help") {
		fmt.Fprintln(out, kviewUsage)
		return 0
	}
	o, attach, err := parseKView(args)
	if err != nil {
		fmt.Fprintf(errOut, "sax kview: %v\n%s\n", err, kviewUsage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := kview(ctx, out, cmmSessions, o, attach); err != nil {
		fmt.Fprintln(errOut, "sax kview:", err)
		return 1
	}
	return 0
}

func parseKView(args []string) (kviewOptions, bool, error) {
	var o kviewOptions
	fs := flag.NewFlagSet("kview", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.scope.Namespace, "n", "", "")
	fs.StringVar(&o.scope.Namespace, "namespace", "", "")
	fs.BoolVar(&o.scope.AllNamespaces, "A", false, "")
	fs.BoolVar(&o.scope.AllNamespaces, "all-namespaces", false, "")
	fs.StringVar(&o.scope.Labels, "l", "", "")
	fs.StringVar(&o.scope.Labels, "selector", "", "")
	fs.StringVar(&o.target.Kubeconfig, "kubeconfig", "", "")
	fs.StringVar(&o.target.Context, "context", "", "")
	fs.BoolVar(&o.exec, "exec", false, "")
	fs.StringVar(&o.container, "c", "", "")
	fs.StringVar(&o.container, "container", "", "")
	fs.StringVar(&o.shell, "shell", "sh", "")
	fs.StringVar(&o.name, "name", "", "")
	fs.Bool("a", false, "")
	fs.Bool("attach", false, "")
	fs.Bool("d", false, "")
	fs.Bool("detach", false, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return o, false, err
	}
	if len(pos) > 0 {
		return o, false, fmt.Errorf("unexpected argument %q", pos[0])
	}
	if o.scope.AllNamespaces && o.scope.Namespace != "" {
		return o, false, errors.New("-n and -A are incompatible")
	}
	return o, wantsAttach(args), nil
}

// kview opens (or completes) the session with a tab per pod.
func kview(ctx context.Context, w io.Writer, run sessionRunner, o kviewOptions, attach bool) error {
	pods, err := kviewPods(ctx, o)
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		return errors.New("no pods match")
	}
	name := o.name
	if name == "" {
		name = kviewName(o.scope)
	}
	tabs := make([]server.TabSpec, 0, len(pods))
	for _, p := range pods {
		tabs = append(tabs, kviewTab(o, p))
	}
	status, err := openView(run, "sax kview", name, tabs)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "POD\tTAB")
	for _, tab := range tabs {
		fmt.Fprintf(tw, "%s\t%s\n", tab.Name, status[tab.Name])
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "session %s: one tab per pod (Ctrl+S n/p or 1-9 to switch, Ctrl+S d to detach; later: sax -a %s)\n", name, name)
	if attach {
		run.Attach(name)
	}
	return nil
}

// kviewPods are the pods the scope selects, without the ones going away;
// for a shell, only running ones.
func kviewPods(ctx context.Context, o kviewOptions) ([]kctl.Pod, error) {
	objs, err := kctl.Client{Runner: kviewRunner, Target: o.target}.Get(ctx, "pods", o.scope)
	if err != nil {
		return nil, err
	}
	var out []kctl.Pod
	for _, obj := range objs {
		var p kctl.Pod
		if err := obj.Into(&p); err != nil {
			return nil, err
		}
		if p.Metadata.DeletionTimestamp != nil || (o.exec && p.Status.Phase != "Running") {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

var sessionUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// kviewName is the session for a scope: k-<namespace>[-<selector>].
func kviewName(s kctl.Selector) string {
	ns := s.Namespace
	switch {
	case s.AllNamespaces:
		ns = "all"
	case ns == "":
		ns = "default"
	}
	name := "k-" + ns
	if s.Labels != "" {
		name += "-" + s.Labels
	}
	name = strings.Trim(sessionUnsafe.ReplaceAllString(name, "-"), "-")
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// kviewTab is a pod's tab: a shell that runs sax k logs -f (or exec), so
// Ctrl-C leaves a shell to look further.
func kviewTab(o kviewOptions, p kctl.Pod) server.TabSpec {
	exe, err := saxExe()
	if err != nil {
		exe = "sax"
	}
	argv := []string{exe, "k", "logs", "--follow", "--all-containers", "--prefix", p.Metadata.Name}
	if o.exec {
		argv = []string{exe, "k", "exec", "--stdin", "--tty", p.Metadata.Name}
		if o.container != "" {
			argv = append(argv, "--container", o.container)
		}
	}
	argv = append(argv, "--namespace", p.Metadata.Namespace)
	argv = append(argv, o.target.Flags()...)
	if o.exec {
		argv = append(argv, "--", o.shell)
	}
	tab := p.Metadata.Name
	if o.scope.AllNamespaces {
		tab = p.Metadata.Namespace + "/" + p.Metadata.Name
	}
	return server.TabSpec{Name: tab, Cmd: []string{userShell()}, Env: []string{"DISABLE_AUTO_UPDATE=true"}, Input: shellJoin(argv)}
}
