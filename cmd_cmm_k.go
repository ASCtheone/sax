//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/cmmk"
	"github.com/asc/sax/internal/kctl"
)

// cmmKCommands are the sax cmm commands that take --k: the project goes
// to a sax k cluster instead of a machine.
var cmmKCommands = map[string]bool{"up": true, "down": true, "ps": true, "config": true, "view": true}

// cmmKRunner runs sax k for sax cmm --k; tests swap in a fake.
var cmmKRunner kctl.Runner = kctl.Default()

// wantsCluster reports whether a command's args ask for the cluster.
func wantsCluster(cmd string, args []string) bool {
	return cmmKCommands[cmd] && (containsFlag(args, "--k") || containsFlag(args, "-k"))
}

// cmmKFlags are the cluster flags every --k command takes.
type cmmKFlags struct {
	target    kctl.Target
	namespace string
}

func (k *cmmKFlags) register(fs *flag.FlagSet) {
	fs.Bool("k", false, "")
	fs.StringVar(&k.target.Kubeconfig, "kubeconfig", "", "")
	fs.StringVar(&k.target.Context, "context", "", "")
	fs.StringVar(&k.namespace, "n", "", "")
	fs.StringVar(&k.namespace, "namespace", "", "")
}

func (k cmmKFlags) deployer(out io.Writer) cmmk.Deployer {
	return cmmk.Deployer{Client: kctl.Client{Runner: cmmKRunner, Target: k.target}, Namespace: k.namespace, Out: out}
}

// cmmK runs a sax cmm command against a cluster: up converts the project
// and applies it, down deletes it, ps lists its pods, config prints the
// objects, view opens a tab per pod.
func cmmK(ctx context.Context, g cmmGlobal, cmd string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var k cmmKFlags
	k.register(fs)
	g.load.Cluster = true
	switch cmd {
	case "up":
		fs.Bool("d", false, "") // a cluster's project always runs detached
		fs.Bool("detach", false, "")
		orphans := fs.Bool("remove-orphans", false, "")
		services, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		g.load.Services = services
		return cmmKUp(ctx, g, k, *orphans, out)
	case "down":
		volumes := fs.Bool("v", false, "")
		fs.BoolVar(volumes, "volumes", false, "")
		if err := parseNoArgs(fs, args); err != nil {
			return err
		}
		return withClusterProject(ctx, g, func(name string) error { return k.deployer(out).Down(ctx, name, *volumes) })
	case "view":
		return cmmKView(ctx, g, k, fs, args, out)
	case "ps":
		fs.Bool("a", false, "") // pods that ended are listed anyway
		fs.Bool("all", false, "")
		quiet := fs.Bool("q", false, "")
		services, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		return withClusterProject(ctx, g, func(name string) error { return k.deployer(out).Ps(ctx, name, services, *quiet) })
	}
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	return cmmKConfig(ctx, g, out)
}

// withClusterProject runs fn with the project's name.
func withClusterProject(ctx context.Context, g cmmGlobal, fn func(name string) error) error {
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return err
	}
	return fn(p.Name)
}

// cmmKConvert loads and converts the project.
func cmmKConvert(ctx context.Context, g cmmGlobal) (string, cmmk.Result, error) {
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return "", cmmk.Result{}, err
	}
	res, err := cmmk.Convert(p, cmmk.Options{ReadFile: os.ReadFile})
	if err != nil {
		return "", cmmk.Result{}, fmt.Errorf("project %s cannot go to a cluster:\n%w", p.Name, err)
	}
	return p.Name, res, nil
}

func cmmKUp(ctx context.Context, g cmmGlobal, k cmmKFlags, orphans bool, out io.Writer) error {
	name, res, err := cmmKConvert(ctx, g)
	if err != nil {
		return err
	}
	if err := k.deployer(out).Up(ctx, name, res, orphans); err != nil {
		return err
	}
	fmt.Fprintf(out, "project %s is on the cluster: sax cmm ps --k, or sax k get all -l %s\n", name, cmmk.Selector(name))
	return nil
}

// cmmKConfig prints the objects up --k would apply, notes first.
func cmmKConfig(ctx context.Context, g cmmGlobal, out io.Writer) error {
	_, res, err := cmmKConvert(ctx, g)
	if err != nil {
		return err
	}
	for _, n := range res.Notes {
		fmt.Fprintln(out, "# note:", n)
	}
	b, err := cmmk.YAML(res.Objects)
	if err != nil {
		return err
	}
	_, err = out.Write(b)
	return err
}

// cmmKView is sax cmm view --k: sax kview of the project's pods, in the
// session cmmk-<project>.
func cmmKView(ctx context.Context, g cmmGlobal, k cmmKFlags, fs *flag.FlagSet, args []string, out io.Writer) error {
	exec := fs.Bool("exec", false, "")
	for _, f := range []string{"a", "attach", "d", "detach"} {
		fs.Bool(f, false, "")
	}
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	return withClusterProject(ctx, g, func(name string) error {
		o := kviewOptions{target: k.target, scope: kctl.Selector{Namespace: k.namespace, Labels: cmmk.Selector(name)},
			exec: *exec, shell: "sh", name: "cmmk-" + name}
		return kview(ctx, out, cmmSessions, o, wantsAttach(args))
	})
}
