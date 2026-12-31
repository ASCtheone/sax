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
       sax k init [--node-name NAME] [--node-ip IP] [--port 6443]
                  [--token-ttl 24h] [--server-args "..."]
                                     make this machine a cluster's control plane
                                     and first node (Linux, as root): installs and
                                     starts the sax-k-server and sax-k-agent units,
                                     and prints the command that joins others
       sax k join https://SERVER:6443 --token TOKEN --ca-cert-hash sha256:HASH
                  [--node-name NAME] [--node-ip IP] [--agent-args "..."]
                  [--behind-nat] [--machine NAME (a Mac)]
                  [--control-plane [--port 6443] [--server-args "..."]]
                                     make this machine a node of that cluster;
                                     with --control-plane (and a control-plane
                                     token) also a control-plane server, which
                                     shares the store through Raft: three
                                     servers keep the cluster up when one fails.
                                     On a Mac, its sax machine (default) is the
                                     node: its agent runs there, behind NAT
                                     (other nodes reach it through the tunnel
                                     it opens to them)
       sax k token create [--ttl 24h] [--control-plane] | list | delete ID
                                     join tokens, on the control plane: those
                                     that also join servers to it get its CA
       sax k members [remove ID] [--kubeconfig FILE]
                                     the control plane's servers, which leads and
                                     which the leader reaches; remove one for good
       sax k status [--kubeconfig FILE]
                                     the cluster's server, nodes and pods
       sax k server [--listen ADDR] [--data-dir DIR] [--host NAME,...]
                    [--controllers=false] [--cluster-cidr CIDR]
                    [--node-cidr-size N] [--service-cidr CIDR]
                    [--advertise-address IP] [--node-grace-period 40s]
                    [--acme-directory URL] [--acme-email ADDR]
                    [--default-toleration-seconds 300] [--event-ttl 1h]
                    [--service-account-issuer URL] [--service-account-jwks-uri URL]
                                     run the control plane (default 127.0.0.1:6443),
                                     its controllers unless told not to; each node
                                     gets a /N (24) of the pods' CIDR (10.244.0.0/16);
                                     services get IPs in 10.96.0.0/12; Ingresses
                                     annotated kubernetes.io/tls-acme: "true" get
                                     certificates from the ACME directory (Let's
                                     Encrypt's)
       sax k kubeconfig [--data-dir DIR] the admin's kubeconfig, for kubectl
       sax k backup FILE [--kubeconfig FILE]
                                     write a consistent copy of the running
                                     server's store to FILE (the admin only)
       sax k restore FILE [--data-dir DIR]
                                     replace the store with a backup, the server
                                     stopped; the replaced one is kept beside it,
                                     and the server is a control plane of one
                                     until the others join it again
       sax k volume backup CLAIM|pv/NAME FILE [-n NS] [--kubeconfig FILE]
       sax k volume restore CLAIM|pv/NAME FILE [-n NS] [--replace]
                                     back a persistent volume's files up to FILE
                                     (a tar, gzipped unless FILE ends in .tar;
                                     - for stdout or stdin), or restore them
                                     into it, through its node's agent (the
                                     admin only); a restore needs the pods that
                                     use the volume stopped, and --replace for
                                     a volume with files
       sax k dashboard [--listen 127.0.0.1:PORT] [--kubeconfig FILE] [--context NAME]
                                     a web dashboard of the cluster, on this machine
                                     (a free port unless --listen), at the URL it
                                     prints with this run's token: it acts with the
                                     kubeconfig's rights (often the admin's)
       sax k agent [--kubeconfig FILE] [--node-name NAME] [--node-ip IP]
                   [--engine SOCKET] [--labels K=V,...] [--pause-image IMAGE]
                   [--listen ADDR] [--max-micro-vms N]
                   [--pod-network=false] [--tunnel-port PORT]
                   [--cluster-domain DOMAIN] [--wireguard auto|kernel|userspace]
                   [--ingress-http ADDR] [--ingress-https ADDR] [--behind-nat]
                                     run the node agent: register this machine as
                                     a node (through any control-plane server, on
                                     to another when one fails) and run its pods
                                     on the sax engine, networked with the other
                                     nodes' through WireGuard (UDP 51820; Linux,
                                     as root), serve them the cluster DNS
                                     (cluster.local), and serve Ingresses of
                                     class sax on :80 and :443 ("" serves none)
                                     (default /run/sax/engine.sock, or DOCKER_HOST)

sax k runs clusters of containers and micro-VMs, with a Kubernetes-
compatible API that kubectl talks to. It is being built (docs/plan/sax-k.md):
so far the server stores Namespaces, ConfigMaps, Nodes, Pods, Deployments
and ReplicaSets; its controllers roll Deployments out to ReplicaSets and
Pods, its scheduler binds pods to nodes, and each node's agent runs
them on the sax engine: in containers, or in micro-VMs for pods with
runtimeClassName: saxvm.

  sudo sax k init                    # node 1
  sudo sax k join https://…          # nodes 2 and 3: the command init printed
  sudo sax k token create --control-plane   # for servers 2 and 3, for HA
  sudo sax k kubeconfig > ~/.kube/config && kubectl get nodes`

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
	// In is the standard input (sax k volume restore NAME -).
	In io.Reader
	// DataDir is the server's directory without --data-dir.
	DataDir string
	// Listen opens the server's listener; tests use a free port.
	Listen func(addr string) (net.Listener, error)
	// Ready, if set, is called once the server serves, with its URL.
	Ready func(url string)
	// Host is the machine init and join set up.
	Host *Host
	// Machine runs commands in a sax machine: a Mac joins through one.
	Machine Machine
	// MacHost is whether this is a Mac, which joins through a sax machine.
	MacHost bool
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
	case "token":
		return e.fail("token", tokenCmd(args[1:], e))
	case "status":
		return e.fail("status", statusCmd(ctx, args[1:], e))
	case "init":
		return e.fail("init", initCmd(ctx, args[1:], e))
	case "join":
		return e.fail("join", joinCmd(ctx, args[1:], e))
	case "members":
		return e.fail("members", membersCmd(ctx, args[1:], e))
	case "backup":
		return e.fail("backup", backupCmd(ctx, args[1:], e))
	case "restore":
		return e.fail("restore", restoreCmd(args[1:], e))
	case "volume":
		return e.fail("volume", volumeCmd(ctx, args[1:], e))
	case "dashboard":
		return e.fail("dashboard", dashboardCmd(ctx, args[1:], e))
	}
	if args[0] == "kubectl" {
		return runKubectl(ctx, args[1:], e)
	}
	if kubectlVerbs[args[0]] {
		return runKubectl(ctx, args, e)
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
