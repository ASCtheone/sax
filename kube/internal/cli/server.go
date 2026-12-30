package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/kubernetes"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/controller"
	"github.com/asc/sax/kube/internal/join"
	"github.com/asc/sax/kube/internal/pki"
	"github.com/asc/sax/kube/internal/store"
)

// storeFile is the store, in the data directory.
const storeFile = "store.db"

func server(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	listen := fs.String("listen", defaultListen, "")
	dir := fs.String("data-dir", e.DataDir, "")
	hostList := fs.String("host", "", "")
	controllers := fs.Bool("controllers", true, "")
	clusterCIDR := fs.String("cluster-cidr", controller.DefaultClusterCIDR, "")
	nodeCIDRSize := fs.Int("node-cidr-size", controller.DefaultNodeCIDRSize, "")
	serviceCIDR := fs.String("service-cidr", apiserver.DefaultServiceCIDR, "")
	advertise := fs.String("advertise-address", "", "")
	tolerate := fs.Int64("default-toleration-seconds", apiserver.DefaultTolerationSeconds, "")
	nodeGrace := fs.Duration("node-grace-period", controller.DefaultNodeGracePeriod, "")
	acmeDir := fs.String("acme-directory", controller.LetsEncrypt, "")
	acmeEmail := fs.String("acme-email", "", "")
	if err := parse(fs, args); err != nil {
		return err
	}
	if err := controller.CheckClusterCIDR(*clusterCIDR, *nodeCIDRSize); err != nil {
		return usageError{err}
	}
	host, port, err := net.SplitHostPort(*listen)
	if err != nil {
		return usageError{fmt.Errorf("--listen %q: %w", *listen, err)}
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(*dir, storeFile))
	if err != nil {
		return err
	}
	defer st.Close()
	srv := apiserver.New(st, e.Build)
	if err := srv.SetServiceCIDR(*serviceCIDR); err != nil {
		return usageError{err}
	}
	if *tolerate < 0 || *nodeGrace < time.Second {
		return usageError{fmt.Errorf("--default-toleration-seconds %d and --node-grace-period %s: must be 0 or more, and at least 1s", *tolerate, *nodeGrace)}
	}
	srv.SetTolerationSeconds(*tolerate)
	if err := srv.Init(); err != nil {
		return err
	}
	if err := srv.EnsureStorageClass(); err != nil {
		return err
	}
	if err := srv.EnsureIngressClass(); err != nil {
		return err
	}
	hosts := hostsFor(host, *hostList)
	if addr, ok := advertiseAddr(*advertise, hosts, port); ok {
		if err := srv.EnsureAPIService(addr); err != nil {
			return err
		}
	} else if *advertise != "" {
		return usageError{fmt.Errorf("--advertise-address %q isn't an IPv4 address", *advertise)}
	}
	certs := pki.New(filepath.Join(*dir, "pki"))
	if err := certs.Ensure(hosts); err != nil {
		return err
	}
	tlsConf, err := certs.ServerTLS()
	if err != nil {
		return err
	}
	url := "https://" + net.JoinHostPort(hosts[0], port)
	kc, err := certs.Kubeconfig(url)
	if err != nil {
		return err
	}
	if err := pki.WriteFile(filepath.Join(*dir, kubeconfigFile), kc, 0o600); err != nil {
		return err
	}
	nodeTLS, err := certs.AdminTLS() // agents' certificates are the CA's: checked
	if err != nil {
		return err
	}
	srv.SetNodeTLS(nodeTLS)
	l, err := e.Listen(*listen)
	if err != nil {
		return err
	}
	logf := func(f string, a ...any) { fmt.Fprintf(e.ErrOut, "sax k server: "+f+"\n", a...) }
	go srv.Compact(ctx, compactEvery, logf)
	if *controllers {
		stop, err := startControllers(ctx, srv, controller.Options{Logf: logf, ClusterCIDR: *clusterCIDR, NodeCIDRSize: *nodeCIDRSize,
			NodeGracePeriod: *nodeGrace, ACME: controller.ACME{Directory: *acmeDir, Email: *acmeEmail}}, e.ErrOut)
		if err != nil {
			return err
		}
		defer stop()
	}
	fmt.Fprintf(e.ErrOut, "sax k server %s: serving on https://%s, kubeconfig in %s (sax k kubeconfig)\n",
		e.Build.Version, l.Addr(), filepath.Join(*dir, kubeconfigFile))
	if e.Ready != nil {
		e.Ready("https://" + l.Addr().String())
	}
	mux := http.NewServeMux()
	mux.Handle(join.SignPath, join.Handler(join.NewTokens(*dir), certs, logf))
	mux.Handle(join.CAPath, join.Handler(join.NewTokens(*dir), certs, logf))
	mux.Handle("/", apiserver.Authenticated(srv.Handler()))
	return apiserver.Serve(ctx, l, &http.Server{Handler: mux, TLSConfig: tlsConf})
}

// startControllers runs the controllers in this process, connected to
// srv in memory; stop stops them and that connection.
func startControllers(ctx context.Context, srv *apiserver.Server, o controller.Options, errOut io.Writer) (stop func(), err error) {
	// client-go logs through klog: its warnings and errors, to our log
	logKlogTo(errOut)
	// the connection outlives the controllers, which release their lease
	// through it as they stop
	serveCtx, stopServing := context.WithCancel(context.WithoutCancel(ctx))
	ctx, cancel := context.WithCancel(ctx)
	pipe := apiserver.NewPipeListener()
	served := make(chan error, 1)
	go func() { served <- apiserver.Serve(serveCtx, pipe, &http.Server{Handler: srv.Handler()}) }()
	client, err := kubernetes.NewForConfig(controller.Config(pipe.DialContext))
	if err != nil {
		cancel()
		stopServing()
		<-served
		return nil, err
	}
	host, _ := os.Hostname()
	ran := make(chan error, 1)
	o.Identity = host + "_" + rand.String(8)
	go func() { ran <- controller.Run(ctx, client, o) }()
	return func() {
		cancel()
		<-ran
		stopServing()
		<-served
	}, nil
}

// advertiseAddr is where pods reach the API server: --advertise-address,
// else the first of hosts that is a non-loopback IPv4 address.
func advertiseAddr(flag string, hosts []string, port string) (netip.AddrPort, bool) {
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	if flag != "" {
		ip, err := netip.ParseAddr(flag)
		return netip.AddrPortFrom(ip, uint16(p)), err == nil && ip.Is4()
	}
	for _, h := range hosts {
		if ip, err := netip.ParseAddr(h); err == nil && ip.Is4() && !ip.IsLoopback() && !ip.IsUnspecified() {
			return netip.AddrPortFrom(ip, uint16(p)), true
		}
	}
	return netip.AddrPort{}, false
}

// hostsFor is the names the server certificate is for, the one the
// kubeconfig uses first: the listen address unless it is a wildcard,
// then --host's.
func hostsFor(listenHost, extra string) []string {
	var hosts []string
	if ip := net.ParseIP(listenHost); listenHost != "" && (ip == nil || !ip.IsUnspecified()) {
		hosts = append(hosts, listenHost)
	}
	for _, h := range strings.Split(extra, ",") {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 0 {
		hosts = append(hosts, "127.0.0.1")
	}
	return hosts
}
