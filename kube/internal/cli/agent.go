package cli

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/agent"
	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/clusterdns"
	"github.com/asc/sax/kube/internal/failover"
	"github.com/asc/sax/kube/internal/hostnet"
)

// defaultEngine is the sax engine's socket on Linux.
const defaultEngine = "/run/sax/engine.sock"

// defaultAgentListen is where the agent serves logs and exec, kubelet's
// port.
const defaultAgentListen = ":10250"

// getNodeCert is the node's certificate; tests replace it.
var getNodeCert = nodeCert

// newHostNet is the node's pod network; tests replace it.
var newHostNet = hostnet.New

// runAgent runs an agent; tests replace it.
var runAgent = func(ctx context.Context, client kubernetes.Interface, engine agent.Engine, o agent.Options) error {
	a, err := agent.New(client, engine, o)
	if err != nil {
		return err
	}
	return a.Run(ctx)
}

func agentCmd(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	dir := fs.String("data-dir", e.DataDir, "")
	kubeconfigPath := fs.String("kubeconfig", "", "")
	host, _ := os.Hostname()
	nodeName := fs.String("node-name", strings.ToLower(host), "")
	nodeIP := fs.String("node-ip", "", "")
	engineSock := fs.String("engine", "", "")
	labelList := fs.String("labels", "", "")
	pause := fs.String("pause-image", agent.PauseImage, "")
	listen := fs.String("listen", defaultAgentListen, "")
	maxVMs := fs.Int64("max-micro-vms", 0, "")
	podNetwork := fs.Bool("pod-network", runtime.GOOS == "linux", "")
	tunnelPort := fs.Int("tunnel-port", agent.DefaultTunnelPort, "")
	clusterDomain := fs.String("cluster-domain", clusterdns.DefaultDomain, "")
	ingressHTTP := fs.String("ingress-http", ":80", "")
	ingressHTTPS := fs.String("ingress-https", ":443", "")
	wireguard := fs.String("wireguard", hostnet.WireGuardAuto, "")
	behindNAT := fs.Bool("behind-nat", false, "")
	if err := parse(fs, args); err != nil {
		return err
	}
	if err := hostnet.CheckWireGuard(*wireguard); err != nil {
		return usageError{err}
	}
	if *tunnelPort < 1 || *tunnelPort > 65535 {
		return usageError{fmt.Errorf("--tunnel-port %d isn't a port", *tunnelPort)}
	}
	if *kubeconfigPath == "" {
		*kubeconfigPath = filepath.Join(*dir, kubeconfigFile)
	}
	labels, err := parseLabels(*labelList)
	if err != nil {
		return usageError{err}
	}
	sock, err := engineSocket(*engineSock, e.Getenv("DOCKER_HOST"))
	if err != nil {
		return usageError{err}
	}
	conf, err := clientcmd.BuildConfigFromFlags("", *kubeconfigPath)
	if err != nil {
		return fmt.Errorf("kubeconfig %s: %w", *kubeconfigPath, err)
	}
	seed, err := failover.HostPort(conf.Host)
	if err != nil {
		return fmt.Errorf("kubeconfig %s: %w", *kubeconfigPath, err)
	}
	// on to another control-plane server when this one fails
	servers := failover.New(filepath.Join(*dir, failover.File), seed)
	failover.Configure(conf, servers)
	cas, err := clusterCAs(conf)
	if err != nil {
		return err
	}
	logKlogTo(e.ErrOut)
	logf := func(f string, a ...any) { fmt.Fprintf(e.ErrOut, "sax k agent: "+f+"\n", a...) }
	if *nodeIP == "" {
		*nodeIP = agent.PrimaryIP()
	}
	// the kubeconfig's user has the node's certificate signed (a server's
	// agent: the admin); the agent then acts as its node alone
	serving, err := getNodeCert(ctx, conf, cas, *dir, *nodeName, *nodeIP, time.Now())
	if err != nil {
		return err
	}
	if conf, err = asNode(conf, serving); err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(conf)
	if err != nil {
		return err
	}
	logf("node %s (%s), engine %s, API servers %s", *nodeName, *nodeIP, sock, strings.Join(servers.Servers(), ", "))
	go reportIdentity(ctx, client, *nodeName, logf)
	go failover.Follow(ctx, client, servers, logf)
	go failover.Probe(ctx, servers, failover.ReadyCheck(conf), logf)
	var hn agent.HostNetwork
	if *podNetwork {
		if hn, err = newHostNet(hostnet.Config{DataDir: *dir, Port: *tunnelPort, WireGuard: *wireguard, Logf: logf}); err != nil {
			return err
		}
	}
	return runAgent(ctx, client, agent.NewDockerEngine(sock, *pause), agent.Options{
		NodeName: *nodeName, NodeIP: *nodeIP, BehindNAT: *behindNAT, PauseImage: *pause, Listen: *listen, ClientCAs: cas, ServingCert: serving, MaxMicroVMs: *maxVMs, Labels: labels, Logf: logf,
		PodNetwork: hn, DataDir: *dir, ClusterDomain: *clusterDomain, IngressHTTP: *ingressHTTP, IngressHTTPS: *ingressHTTPS,
		Version: fmt.Sprintf("v%s.%s.0-sax.%s", apiserver.KubernetesMajor, apiserver.KubernetesMinor, strings.TrimPrefix(e.Build.Version, "v")),
	})
}

// clusterCAs are the cluster's CA certificates, from the kubeconfig: the
// agent's server takes clients (the API server) with certificates they
// signed. Without any, it takes none.
func clusterCAs(conf *rest.Config) (*x509.CertPool, error) {
	pem := conf.TLSClientConfig.CAData
	if len(pem) == 0 && conf.TLSClientConfig.CAFile != "" {
		b, err := os.ReadFile(conf.TLSClientConfig.CAFile)
		if err != nil {
			return nil, err
		}
		pem = b
	}
	if len(pem) == 0 {
		return nil, errors.New("the kubeconfig has no certificate authority: the agent couldn't check who asks for logs and exec")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("the kubeconfig's certificate authority has no certificate")
	}
	return pool, nil
}

// engineSocket is the engine's socket: --engine's, else DOCKER_HOST's (a
// unix:// one), else the default.
func engineSocket(flagValue, dockerHost string) (string, error) {
	v := flagValue
	if v == "" {
		v = dockerHost
	}
	if v == "" {
		return defaultEngine, nil
	}
	if p, ok := strings.CutPrefix(v, "unix://"); ok {
		return p, nil
	}
	if strings.Contains(v, "://") {
		return "", fmt.Errorf("engine %q: only a unix socket is supported", v)
	}
	return v, nil
}

// parseLabels is KEY=VALUE,...
func parseLabels(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		if kv = strings.TrimSpace(kv); kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--labels: %q isn't KEY=VALUE", kv)
		}
		out[k] = v
	}
	return out, nil
}
