package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/join"
	"github.com/asc/sax/kube/internal/pki"
)

// nodeKubeconfigFile is a joined node's kubeconfig, in its data directory,
// with its certificate; caFile is the cluster's CA.
const (
	nodeKubeconfigFile = "node.kubeconfig"
	caFile             = "ca.crt"
)

// readyTimeout is how long init waits for its server.
var readyTimeout = 2 * time.Minute

// nodeFlags are init's and join's flags for this machine's node.
type nodeFlags struct{ name, ip *string }

func addNodeFlags(fs *flag.FlagSet, h *Host) nodeFlags {
	host, _ := h.Hostname()
	return nodeFlags{fs.String("node-name", strings.ToLower(host), ""), fs.String("node-ip", "", "")}
}

// check fills in the address and checks both.
func (n nodeFlags) check(h *Host) error {
	if errs := validation.IsDNS1123Subdomain(*n.name); len(errs) > 0 {
		return usageError{fmt.Errorf("--node-name %q: %s", *n.name, strings.Join(errs, "; "))}
	}
	if *n.ip == "" {
		*n.ip = h.NodeIP()
	}
	if ip := net.ParseIP(*n.ip); ip == nil || ip.To4() == nil || ip.IsLoopback() {
		return usageError{fmt.Errorf("--node-ip %q: an IPv4 address other nodes reach this one at", *n.ip)}
	}
	return nil
}

// ready checks init and join may run here.
func (e Env) ready(cmd string) error {
	if e.Host == nil || !e.Host.Root() {
		return fmt.Errorf("run it as root: it installs systemd units (sudo %s %s)", e.prog(), cmd)
	}
	if e.Host.installed(agentUnit) {
		return fmt.Errorf("this machine is already in a cluster (%s): sax k status", e.Host.envFile(agentUnit))
	}
	return nil
}

func initCmd(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	node := addNodeFlags(fs, e.Host)
	port := fs.Int("port", 6443, "")
	ttl := fs.Duration("token-ttl", join.DefaultTokenTTL, "")
	extra := fs.String("server-args", "", "")
	if err := parse(fs, args); err != nil {
		return err
	}
	if err := e.ready("init"); err != nil {
		return err
	}
	if err := node.check(e.Host); err != nil {
		return err
	}
	if *port < 1 || *port > 65535 {
		return usageError{fmt.Errorf("--port %d isn't a port", *port)}
	}
	if err := e.startControlPlane(ctx, node, *port, *extra, ""); err != nil {
		return err
	}
	url := "https://" + net.JoinHostPort(*node.ip, strconv.Itoa(*port))
	cmd, err := joinCommand(e, url, *ttl, false)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Out, e.say(`sax k cluster at %s, with this machine as node %s.

kubectl:     sudo sax k kubeconfig > ~/.kube/config
other nodes: sudo %s
             (the token lasts %s; sax k token create makes another)
`), url, *node.name, cmd, *ttl)
	return nil
}

// startControlPlane installs and starts this machine's server, waits for
// it, then installs its agent, a node of the cluster.
func (e Env) startControlPlane(ctx context.Context, node nodeFlags, port int, extra, agentExtra string) error {
	serverArgs := append([]string{"--listen", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)),
		"--host", *node.ip + "," + *node.name, "--advertise-address", *node.ip, "--data-dir", e.DataDir}, strings.Fields(extra)...)
	if err := e.Host.install(ctx, serverUnit, "server", serverDescription, serverArgs); err != nil {
		return err
	}
	kc := filepath.Join(e.DataDir, kubeconfigFile)
	fmt.Fprintf(e.ErrOut, "%s: started the control plane; waiting for it…\n", e.prog())
	if err := waitServer(ctx, kc, readyTimeout); err != nil {
		return err
	}
	return e.Host.install(ctx, agentUnit, "agent", agentDescription, append([]string{"--node-name", *node.name, "--node-ip", *node.ip,
		"--data-dir", e.DataDir, "--kubeconfig", kc}, strings.Fields(agentExtra)...))
}

// joinControlPlane joins this machine's server to the control plane at
// server, then starts it and its agent.
func (e Env) joinControlPlane(ctx context.Context, c join.Client, node nodeFlags, port int, extra, agentExtra string) error {
	if _, err := os.Stat(filepath.Join(e.DataDir, raftDir, "raft.db")); err == nil {
		return fmt.Errorf("%s already holds a control-plane server's data", e.DataDir)
	}
	id, err := newRaftID()
	if err != nil {
		return err
	}
	url := "https://" + net.JoinHostPort(*node.ip, strconv.Itoa(port))
	res, err := c.JoinControlPlane(ctx, id, url)
	if err != nil {
		return err
	}
	certs := pki.New(filepath.Join(e.DataDir, "pki"))
	if err := certs.InstallCA([]byte(res.CA), []byte(res.CAKey)); err != nil {
		return err
	}
	// a server before k5.4 sends no key: this one then makes its own, and
	// its tokens are good on it alone
	if res.SAKey != "" {
		if err := certs.InstallSAKey([]byte(res.SAKey)); err != nil {
			return err
		}
	}
	if err := writeRaftID(e.DataDir, id); err != nil {
		return err
	}
	if err := writeJoin(e.DataDir, res.Cluster, res.Members); err != nil {
		return err
	}
	fmt.Fprintf(e.ErrOut, "%s: added to the control plane (%d servers); starting this one before the others miss it…\n", e.prog(), len(res.Members))
	if err := e.startControlPlane(ctx, node, port, extra, agentExtra); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "joined %s as control-plane server %s (and node): kubectl get nodes shows it once its agent registers it\n", c.Server, *node.name)
	return nil
}

// joinCommand makes a token and is the command that joins with it: a
// node, or a control-plane server.
func joinCommand(e Env, url string, ttl time.Duration, controlPlane bool) (string, error) {
	tokens := join.NewTokens(e.DataDir)
	create, flag := tokens.Create, ""
	if controlPlane {
		create, flag = tokens.CreateControlPlane, " --control-plane"
	}
	tok, err := create(ttl)
	if err != nil {
		return "", err
	}
	ca, err := pki.New(filepath.Join(e.DataDir, "pki")).CAPEM()
	if err != nil {
		return "", err
	}
	hash, err := join.CAHash(ca)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s join %s --token %s --ca-cert-hash %s%s", e.prog(), url, tok, hash, flag), nil
}

// waitServer waits until the server kubeconfig names answers through it.
func waitServer(ctx context.Context, kubeconfig string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		if last = pingServer(kubeconfig); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the control plane didn't answer in %s (journalctl -u %s): %w", timeout, serverUnit, last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func pingServer(kubeconfig string) error {
	conf, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return err
	}
	conf.Timeout = 5 * time.Second
	client, err := kubernetes.NewForConfig(conf)
	if err != nil {
		return err
	}
	_, err = client.Discovery().ServerVersion()
	return err
}

func joinCmd(ctx context.Context, args []string, e Env) error {
	if e.MacHost {
		return machineJoin(ctx, args, e)
	}
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	node := addNodeFlags(fs, e.Host)
	token := fs.String("token", "", "")
	hash := fs.String("ca-cert-hash", "", "")
	extra := fs.String("agent-args", "", "")
	controlPlane := fs.Bool("control-plane", false, "")
	port := fs.Int("port", 6443, "")
	serverArgs := fs.String("server-args", "", "")
	behindNAT := fs.Bool("behind-nat", false, "")
	var server string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		server, args = args[0], args[1:]
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	if !strings.HasPrefix(server, "https://") || *token == "" || *hash == "" {
		return usageError{errors.New("join https://SERVER:6443 --token TOKEN --ca-cert-hash sha256:HASH (sax k init printed it)")}
	}
	if _, err := join.ParseToken(*token); err != nil {
		return usageError{err}
	}
	if err := e.ready("join"); err != nil {
		return err
	}
	if err := node.check(e.Host); err != nil {
		return err
	}
	if *port < 1 || *port > 65535 {
		return usageError{fmt.Errorf("--port %d isn't a port", *port)}
	}
	if *controlPlane && *behindNAT {
		return usageError{errors.New("a server behind NAT can't be in the control plane: the other servers can't reach it")}
	}
	if *controlPlane {
		return e.joinControlPlane(ctx, join.Client{Server: server, Token: *token, CAHash: *hash}, node, *port, *serverArgs, *extra)
	}
	creds, err := join.Client{Server: server, Token: *token, CAHash: *hash}.Sign(ctx, *node.name, []net.IP{net.ParseIP(*node.ip)}, nil)
	if err != nil {
		return err
	}
	kc, err := writeNodeCredentials(e.DataDir, server, *node.name, creds)
	if err != nil {
		return err
	}
	agentArgs := append([]string{"--node-name", *node.name, "--node-ip", *node.ip, "--data-dir", e.DataDir, "--kubeconfig", kc},
		strings.Fields(*extra)...)
	if *behindNAT {
		agentArgs = append(agentArgs, "--behind-nat")
	}
	if err := e.Host.install(ctx, agentUnit, "agent", agentDescription, agentArgs); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "joined %s as node %s: kubectl get nodes shows it once its agent registers it\n", server, *node.name)
	return nil
}

// writeNodeCredentials writes a node's CA, certificate, key and a
// kubeconfig with them, and is the kubeconfig's path.
func writeNodeCredentials(dir, server, node string, c join.Credentials) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{{caFile, c.CA, 0o644}, {nodeCertFile, c.Cert, 0o644}, {nodeKeyFile, c.Key, 0o600}} {
		if err := pki.WriteFile(filepath.Join(dir, f.name), f.data, f.mode); err != nil {
			return "", err
		}
	}
	kc := filepath.Join(dir, nodeKubeconfigFile)
	text := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: sax-k
  cluster:
    server: %s
    certificate-authority: %s
users:
- name: %s%s
  user:
    client-certificate: %s
    client-key: %s
contexts:
- name: sax-k
  context:
    cluster: sax-k
    user: %s%s
current-context: sax-k
`, server, filepath.Join(dir, caFile), join.NodeUserPrefix, node, filepath.Join(dir, nodeCertFile), filepath.Join(dir, nodeKeyFile),
		join.NodeUserPrefix, node)
	return kc, pki.WriteFile(kc, []byte(text), 0o600)
}
