package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// LeaseName is the Lease in kube-system the controllers' leader holds.
const LeaseName = "sax-k-controller-manager"

// Options are how the controllers run.
type Options struct {
	// Identity is this process's, in the lease.
	Identity string
	// Logf logs; nil discards.
	Logf Logf
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// LeaseDuration, RenewDeadline and RetryPeriod are leader election's
	// timings; zero is 15s, 10s and 2s.
	LeaseDuration, RenewDeadline, RetryPeriod time.Duration
	// Workers is each controller's workers; zero is 5.
	Workers int
	// ClusterCIDR is the pods' addresses, NodeCIDRSize the prefix of
	// each node's share of it; zero: DefaultClusterCIDR and
	// DefaultNodeCIDRSize.
	ClusterCIDR  string
	NodeCIDRSize int
	// NodeGracePeriod is how long a node may be silent before it is
	// NotReady; zero is DefaultNodeGracePeriod.
	NodeGracePeriod time.Duration
	// ACME is where Ingresses' certificates come from.
	ACME ACME
	// RootCA is the cluster's CA (PEM), published in every namespace for
	// pods; none: not published.
	RootCA []byte
	// Dynamic is a client for any kind, for the garbage collector to
	// collect custom resources, and what they own; nil: only built-in kinds.
	Dynamic dynamic.Interface
	// Recorders gives each controller its event recorder; nil: Events
	// written through the client.
	Recorders Recorders
}

func (o *Options) defaults() {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.LeaseDuration == 0 {
		o.LeaseDuration, o.RenewDeadline, o.RetryPeriod = 15*time.Second, 10*time.Second, 2*time.Second
	}
	if o.NodeGracePeriod == 0 {
		o.NodeGracePeriod = DefaultNodeGracePeriod
	}
	if o.ClusterCIDR == "" {
		o.ClusterCIDR = DefaultClusterCIDR
	}
	if o.NodeCIDRSize == 0 {
		o.NodeCIDRSize = DefaultNodeCIDRSize
	}
	if o.Workers == 0 {
		o.Workers = 5
	}
}

// Run runs the controllers while this process leads, until ctx ends,
// standing for election again if it loses the lease.
func Run(ctx context.Context, client kubernetes.Interface, o Options) error {
	o.defaults()
	if _, err := parseClusterCIDR(o.ClusterCIDR, o.NodeCIDRSize); err != nil {
		return err
	}
	if o.Identity == "" {
		return errors.New("controllers: an identity is required")
	}
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: metav1.NamespaceSystem, Name: LeaseName},
		Client:     client.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: o.Identity},
	}
	for ctx.Err() == nil {
		le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
			Lock: lock, Name: LeaseName, ReleaseOnCancel: true,
			LeaseDuration: o.LeaseDuration, RenewDeadline: o.RenewDeadline, RetryPeriod: o.RetryPeriod,
			Callbacks: leaderelection.LeaderCallbacks{
				OnStartedLeading: func(ctx context.Context) {
					o.Logf("controllers: leading as %s", o.Identity)
					if err := runControllers(ctx, client, o); err != nil {
						o.Logf("controllers: %v", err)
					}
				},
				OnStoppedLeading: func() { o.Logf("controllers: no longer leading") },
			},
		})
		if err != nil {
			return fmt.Errorf("controllers: %w", err)
		}
		le.Run(ctx)
	}
	return nil
}

// starter makes a controller's loop on the shared informers.
type starter struct {
	name    string
	workers int // zero: Options.Workers
	start   func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error)
}

// registered are the controllers other files add with register (from
// init), run after the built-in ones, so that a new controller needs no
// change here.
var registered []starter

// register adds a controller; call it from init.
func register(s starter) { registered = append(registered, s) }

// runControllers runs the controllers until ctx ends.
func runControllers(ctx context.Context, client kubernetes.Interface, o Options) error {
	f := informers.NewSharedInformerFactory(client, 0)
	rs, err := newReplicaSets(client, f, o.Now, o.Logf)
	if err != nil {
		return err
	}
	d, err := newDeployments(client, f, o.Now, o.Logf)
	if err != nil {
		return err
	}
	g, err := newGC(client, f, o.Logf)
	if err != nil {
		return err
	}
	if o.Dynamic != nil {
		g.custom = newCustomGC(g, o.Dynamic)
	}
	sch, err := newScheduler(client, f, o.Logf)
	if err != nil {
		return err
	}
	cluster, err := parseClusterCIDR(o.ClusterCIDR, o.NodeCIDRSize)
	if err != nil {
		return err
	}
	ipam, err := newNodeIPAM(client, f, cluster, o.NodeCIDRSize, o.Logf)
	if err != nil {
		return err
	}
	eps, err := newEndpointSlices(client, f, o.Logf)
	if err != nil {
		return err
	}
	lifecycle := newNodeLifecycle(client, f, o)
	pdb, err := newDisruption(client, f, o.Now, o.Logf)
	if err != nil {
		return err
	}
	sts, err := newStatefulSets(client, f, o.Now, o.Logf)
	if err != nil {
		return err
	}
	ds, err := newDaemonSets(client, f, o.Now, o.Logf)
	if err != nil {
		return err
	}
	jobCtl, err := newJobs(client, f, o.Now, o.Logf)
	if err != nil {
		return err
	}
	cron, err := newCronJobs(client, f, o.Now, o.Logf)
	if err != nil {
		return err
	}
	vols, err := newVolumes(client, f, o.Logf)
	if err != nil {
		return err
	}
	ingStatus, err := newIngressStatus(client, f, o.Logf)
	if err != nil {
		return err
	}
	certs, err := newACMECerts(client, f, o.ACME, o.Now, o.Logf)
	if err != nil {
		return err
	}
	loops := []*loop{rs.loop, d.loop, g.loop, sch.loop, ipam.loop, eps.loop, jobCtl.loop, cron.loop, ds.loop, sts.loop, pdb.loop, vols.loop, ingStatus.loop, certs.loop}
	workers := map[*loop]int{sch.loop: 1, ipam.loop: 1} // one at a time: each placement or CIDR counts in the next
	for _, st := range registered {
		l, err := st.start(client, f, o)
		if err != nil {
			return fmt.Errorf("%s: %w", st.name, err)
		}
		loops = append(loops, l)
		if st.workers > 0 {
			workers[l] = st.workers
		}
	}
	rec, stopEvents := startRecorders(ctx, client, o)
	defer stopEvents()
	rs.events, d.events, sch.events = rec(componentReplicaSet), rec(componentDeployment), rec(componentScheduler)
	sts.events, ds.events, jobCtl.events = rec(componentStatefulSet), rec(componentDaemonSet), rec(componentJob)
	lifecycle.events = rec(componentNodeLifecycle)
	f.Start(ctx.Done())
	defer f.Shutdown()
	for typ, ok := range f.WaitForCacheSync(ctx.Done()) {
		if !ok {
			return fmt.Errorf("the %v cache didn't sync", typ)
		}
	}
	if g.custom != nil {
		if err := g.custom.start(ctx); err != nil {
			return err
		}
	}
	done := make(chan struct{}, len(loops)+1)
	go func() {
		lifecycle.run(ctx, min(5*time.Second, o.NodeGracePeriod/4))
		done <- struct{}{}
	}()
	for _, l := range loops {
		n := o.Workers
		if w, ok := workers[l]; ok {
			n = w
		}
		go func() {
			l.run(ctx, n)
			done <- struct{}{}
		}()
	}
	for range len(loops) + 1 {
		<-done
	}
	return nil
}

// Config is a client configuration for the API server through dial: the
// server's own connection to itself (apiserver.PipeListener), in JSON.
func Config(dial func(ctx context.Context, network, address string) (net.Conn, error)) *rest.Config {
	return &rest.Config{
		Host: "http://sax-k-internal", Dial: dial, UserAgent: "sax-k-controllers",
		ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"},
		QPS:           -1, // no client-side rate limit: the server is in the process
	}
}
