package cli

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/controller"
	"github.com/asc/sax/kube/internal/failover"
	"github.com/asc/sax/kube/internal/join"
	"github.com/asc/sax/kube/internal/pki"
	"github.com/asc/sax/kube/internal/replica"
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
	saIssuer := fs.String("service-account-issuer", apiserver.DefaultIssuer, "")
	saJWKS := fs.String("service-account-jwks-uri", "", "")
	eventTTL := fs.Duration("event-ttl", apiserver.DefaultEventTTL, "")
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
	if *eventTTL < time.Second {
		return usageError{fmt.Errorf("--event-ttl %s: must be at least 1s", *eventTTL)}
	}
	if *tolerate < 0 || *nodeGrace < time.Second {
		return usageError{fmt.Errorf("--default-toleration-seconds %d and --node-grace-period %s: must be 0 or more, and at least 1s", *tolerate, *nodeGrace)}
	}
	hosts := hostsFor(host, *hostList)
	addr, advertised := advertiseAddr(*advertise, hosts, port)
	if !advertised && *advertise != "" {
		return usageError{fmt.Errorf("--advertise-address %q isn't an IPv4 address", *advertise)}
	}
	certs := pki.New(filepath.Join(*dir, "pki"))
	if err := certs.Ensure(append(slices.Clone(hosts), serviceIP(*serviceCIDR)...)); err != nil {
		return err
	}
	tlsConf, err := certs.ServerTLS()
	if err != nil {
		return err
	}
	nodeTLS, err := certs.AdminTLS() // agents' certificates are the CA's: checked
	if err != nil {
		return err
	}
	logf := func(f string, a ...any) { fmt.Fprintf(e.ErrOut, "sax k server: "+f+"\n", a...) }
	st, err := store.Open(filepath.Join(*dir, storeFile))
	if err != nil {
		return err
	}
	id, err := raftID(*dir)
	if err != nil {
		st.Close()
		return err
	}
	peerHost := hosts[0]
	if advertised {
		peerHost = addr.Addr().String()
	}
	rep, raftTransport, err := startReplica(*dir, st, replica.Member{ID: id, URL: "https://" + net.JoinHostPort(peerHost, port)}, nodeTLS, logf)
	if err != nil {
		st.Close()
		return err
	}
	defer rep.Close()
	defer raftTransport.Close()
	cluster, err := clusterID(*dir)
	if err != nil {
		return err
	}
	// serve the peers (Raft, joins) at once: the store waits for them;
	// the API once the store answers
	l, err := e.Listen(*listen)
	if err != nil {
		return err
	}
	var api atomic.Pointer[http.Handler]
	mux := http.NewServeMux()
	mux.Handle(join.SignPath, join.Handler(join.NewTokens(*dir), certs, logf))
	mux.Handle(join.CAPath, join.Handler(join.NewTokens(*dir), certs, logf))
	mux.Handle(join.ControlPlanePath, join.ControlPlaneHandler(join.NewTokens(*dir), controlPlane{PKI: certs, rep: rep, cluster: cluster}, logf))
	mux.Handle(replica.RaftPath, peersOnly(raftTransport))
	mux.Handle(MembersPath, peersOnly(membersHandler(rep)))
	mux.Handle(MembersPath+"/", peersOnly(membersHandler(rep)))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := api.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
		http.Error(w, "the control plane is starting", http.StatusServiceUnavailable)
	}))
	serveCtx, stopServing := context.WithCancel(ctx)
	defer stopServing()
	served := make(chan error, 1)
	go func() { served <- apiserver.Serve(serveCtx, l, &http.Server{Handler: mux, TLSConfig: tlsConf}) }()
	srv, err := e.startAPI(ctx, apiConfig{rep: rep, certs: certs, nodeTLS: nodeTLS, dir: *dir, serviceCIDR: *serviceCIDR,
		tolerate: *tolerate, url: "https://" + net.JoinHostPort(hosts[0], port), advertise: addr, advertised: advertised, logf: logf,
		saIssuer: *saIssuer, saJWKS: *saJWKS})
	if err != nil {
		stopServing()
		<-served
		return err
	}
	go srv.Compact(ctx, compactEvery, logf)
	go srv.ExpireEvents(ctx, *eventTTL, 0, logf)
	go srv.ScrapeMetrics(ctx, apiserver.MetricsResolution, logf)
	if *controllers {
		rootCA, err := certs.CAPEM()
		if err != nil {
			stopServing()
			<-served
			return err
		}
		stop, err := startControllers(ctx, srv, controller.Options{Logf: logf, ClusterCIDR: *clusterCIDR, NodeCIDRSize: *nodeCIDRSize,
			NodeGracePeriod: *nodeGrace, ACME: controller.ACME{Directory: *acmeDir, Email: *acmeEmail}, RootCA: rootCA}, e.ErrOut)
		if err != nil {
			stopServing()
			<-served
			return err
		}
		defer stop()
	}
	h := srv.Authenticated(srv.Handler())
	api.Store(&h)
	fmt.Fprintf(e.ErrOut, "sax k server %s: serving on https://%s, kubeconfig in %s (sax k kubeconfig)\n",
		e.Build.Version, l.Addr(), filepath.Join(*dir, kubeconfigFile))
	if e.Ready != nil {
		e.Ready("https://" + l.Addr().String())
	}
	return <-served
}

// readyTimeoutStore bounds /readyz's read of the store: longer, and the
// server has lost its quorum.
const readyTimeoutStore = 2 * time.Second

// apiConfig is what the API server starts with.
type apiConfig struct {
	rep         *replica.Replica
	certs       *pki.PKI
	nodeTLS     *tls.Config
	dir         string
	serviceCIDR string
	tolerate    int64
	url         string
	advertise   netip.AddrPort
	advertised  bool
	logf        func(string, ...any)
	// saIssuer and saJWKS are the service account tokens' issuer and
	// the discovery document's jwks_uri ("": under the issuer)
	saIssuer, saJWKS string
}

// startAPI waits for the store, then sets the API server up on it and
// writes the admin's kubeconfig.
func (e Env) startAPI(ctx context.Context, c apiConfig) (*apiserver.Server, error) {
	if err := waitStore(ctx, c.rep, c.logf); err != nil {
		return nil, err
	}
	srv := apiserver.New(c.rep, e.Build)
	srv.SetLeader(c.rep.IsLeader)
	srv.SetReadyCheck(func() error { return c.rep.Ready(readyTimeoutStore) })
	if err := srv.SetServiceCIDR(c.serviceCIDR); err != nil {
		return nil, usageError{err}
	}
	srv.SetTolerationSeconds(c.tolerate)
	for _, ensure := range []func() error{srv.Init, srv.EnsureBuiltinObjects, srv.EnsureStorageClass, srv.EnsureIngressClass} {
		if err := ensure(); err != nil {
			return nil, err
		}
	}
	if err := srv.EnableRBAC(ctx, c.logf); err != nil {
		return nil, err
	}
	saKey, err := c.certs.ServiceAccountKey()
	if err != nil {
		return nil, err
	}
	ca, err := c.certs.CAPEM()
	if err != nil {
		return nil, err
	}
	if err := srv.EnableServiceAccountTokens(apiserver.ServiceAccountTokens{Key: saKey, Issuer: c.saIssuer, JWKSURI: c.saJWKS, CA: ca}); err != nil {
		return nil, err
	}
	if err := srv.EnableAdmissionPolicies(ctx, c.logf); err != nil {
		return nil, err
	}
	// webhooks last: Kubernetes calls them after its built-in admission
	if err := srv.EnableAdmissionWebhooks(ctx, c.logf); err != nil {
		return nil, err
	}
	// every server serves the CRDs in the store, whichever made them
	go srv.SyncCRDs(ctx, c.logf)
	advertise := c.advertise
	if !c.advertised {
		advertise = netip.AddrPort{}
	}
	go serveAPIService(ctx, srv, c.rep, advertise, failover.New(filepath.Join(c.dir, failover.File), ""), c.logf)
	kc, err := c.certs.Kubeconfig(c.url)
	if err != nil {
		return nil, err
	}
	if err := pki.WriteFile(filepath.Join(c.dir, kubeconfigFile), kc, 0o600); err != nil {
		return nil, err
	}
	srv.SetNodeTLS(c.nodeTLS)
	return srv, nil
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
	go func() {
		served <- apiserver.Serve(serveCtx, pipe, &http.Server{Handler: apiserver.AsUser(srv.Handler(), apiserver.InternalUser)})
	}()
	client, err := kubernetes.NewForConfig(controller.Config(pipe.DialContext))
	if err != nil {
		cancel()
		stopServing()
		<-served
		return nil, err
	}
	// for the garbage collector, which collects custom resources too
	if o.Dynamic, err = dynamic.NewForConfig(controller.Config(pipe.DialContext)); err != nil {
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
