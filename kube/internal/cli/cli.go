// Package cli is the sax k command line: sax k … or sxk …, run by the sax
// core as the k module's binary, sax-k.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asc/sax/kube/internal/apiserver"
)

// ProgEnv is how the core tells a module the way the user typed the
// command: "sxk" or "sax k" (the core's modules.ProgEnv).
const ProgEnv = "SAX_PROG"

const usage = `usage: sax k version                 this module's version
       sax k server [--listen ADDR] [--data-dir DIR] [--host NAME,...]
                    [--controllers=false] [--cluster-cidr CIDR]
                    [--node-cidr-size N] [--service-cidr CIDR]
                    [--advertise-address IP] [--node-grace-period 40s]
                    [--default-toleration-seconds 300]
                                     run the control plane (default 127.0.0.1:6443),
                                     its controllers unless told not to; each node
                                     gets a /N (24) of the pods' CIDR (10.244.0.0/16);
                                     services get IPs in 10.96.0.0/12
       sax k kubeconfig [--data-dir DIR] the admin's kubeconfig, for kubectl
       sax k agent [--kubeconfig FILE] [--node-name NAME] [--node-ip IP]
                   [--engine SOCKET] [--labels K=V,...] [--pause-image IMAGE]
                   [--listen ADDR] [--max-micro-vms N]
                   [--pod-network=false] [--tunnel-port PORT]
                   [--cluster-domain DOMAIN]
                                     run the node agent: register this machine as
                                     a node and run its pods on the sax engine,
                                     networked with the other nodes' through
                                     WireGuard (UDP 51820; Linux, as root), and
                                     serve them the cluster DNS (cluster.local)
                                     (default /run/sax/engine.sock, or DOCKER_HOST)

sax k runs clusters of containers and micro-VMs, with a Kubernetes-
compatible API that kubectl talks to. It is being built (docs/plan/sax-k.md):
so far the server stores Namespaces, ConfigMaps, Nodes, Pods, Deployments
and ReplicaSets; its controllers roll Deployments out to ReplicaSets and
Pods, its scheduler binds pods to nodes, and each node's agent runs
them on the sax engine: in containers, or in micro-VMs for pods with
runtimeClassName: saxvm.

  sax k server &
  sax k kubeconfig > ~/.kube/sax-k && KUBECONFIG=~/.kube/sax-k kubectl get ns`

// defaultListen is where the server listens without --listen.
const defaultListen = "127.0.0.1:6443"

// compactEvery is how often the server compacts its store.
const compactEvery = 5 * time.Minute

// kubeconfigFile is the admin's kubeconfig, in the data directory.
const kubeconfigFile = "admin.kubeconfig"

// Env is what a run needs from the process.
type Env struct {
	Build  apiserver.Build
	Getenv func(string) string
	Out    io.Writer
	ErrOut io.Writer
	// DataDir is the server's directory without --data-dir.
	DataDir string
	// Listen opens the server's listener; tests use a free port.
	Listen func(addr string) (net.Listener, error)
	// Ready, if set, is called once the server serves, with its URL.
	Ready func(url string)
}

// DefaultDataDir is where the server keeps its store and certificates:
// /var/lib/sax/k as root, else ~/.sax/k.
func DefaultDataDir(euid int, home string) string {
	if euid == 0 {
		return "/var/lib/sax/k"
	}
	return filepath.Join(home, ".sax", "k")
}

// prog is the command as the user typed it.
func (e Env) prog() string {
	if e.Getenv(ProgEnv) == "sxk" {
		return "sxk"
	}
	return "sax k"
}

// say writes s with "sax k" named the way the user typed it.
func (e Env) say(s string) string {
	if p := e.prog(); p != "sax k" {
		return strings.ReplaceAll(s, "sax k ", p+" ")
	}
	return s
}

// Run runs a sax k command line (args after "k") and returns the exit
// code. ctx ends the server.
func Run(ctx context.Context, args []string, e Env) int {
	if len(args) == 0 {
		fmt.Fprintln(e.ErrOut, e.say(usage))
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprintln(e.Out, e.say(usage)+"\n\nsxk is short for sax k.")
		return 0
	case "version", "v":
		fmt.Fprintf(e.Out, "%s %s (Kubernetes API %s.%s)\n", e.prog(), e.Build.Version, apiserver.KubernetesMajor, apiserver.KubernetesMinor)
		return 0
	case "server":
		return e.fail("server", server(ctx, args[1:], e))
	case "kubeconfig":
		return e.fail("kubeconfig", kubeconfig(args[1:], e))
	case "agent":
		return e.fail("agent", agentCmd(ctx, args[1:], e))
	}
	fmt.Fprintf(e.ErrOut, "%s: unknown command %q\n%s\n", e.prog(), args[0], e.say(usage))
	return 2
}

// fail reports err for command cmd and returns the exit code.
func (e Env) fail(cmd string, err error) int {
	if err == nil {
		return 0
	}
	var u usageError
	if errors.As(err, &u) {
		fmt.Fprintf(e.ErrOut, "%s %s: %v\n%s\n", e.prog(), cmd, err, e.say(usage))
		return 2
	}
	fmt.Fprintf(e.ErrOut, "%s %s: %s\n", e.prog(), cmd, e.say(err.Error()))
	return 1
}

type usageError struct{ error }

// parse parses a command's flags, which take no arguments after them.
func parse(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Errorf("unexpected argument %q", fs.Arg(0))}
	}
	return nil
}

func kubeconfig(args []string, e Env) error {
	fs := flag.NewFlagSet("kubeconfig", flag.ContinueOnError)
	dir := fs.String("data-dir", e.DataDir, "")
	if err := parse(fs, args); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(*dir, kubeconfigFile))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no kubeconfig in %s: start the server first (sax k server)", *dir)
	}
	if err != nil {
		return err
	}
	_, err = e.Out.Write(b)
	return err
}
