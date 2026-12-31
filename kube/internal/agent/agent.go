package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"

	"github.com/asc/sax/kube/internal/clusterdns"
)

// Options are how the agent runs.
type Options struct {
	// NodeName is the node it registers and runs pods for.
	NodeName string
	// NodeIP is its address; "" finds it.
	NodeIP string
	// BehindNAT is a node other nodes can't reach at NodeIP (a Mac's sax
	// machine): it reaches them, its tunnel's peers keep the address its
	// packets come from, and its address is its tunnel's, once it has one.
	BehindNAT bool
	// Version is the node's kubelet version, as kubectl shows it.
	Version string
	// Listen is the address of the agent's server, for logs and exec
	// ("" serves none); ClientCAs, if set, are what its clients'
	// certificates are checked against.
	Listen    string
	ClientCAs *x509.CertPool
	// ServingCert is the server's certificate, the cluster CA's for the
	// node; nil: one of its own.
	ServingCert *tls.Certificate
	// DataDir keeps the agent's files: pods' resolv.conf.
	DataDir string
	// ClusterDomain is the cluster's DNS domain; "" is cluster.local.
	ClusterDomain string
	// DNSListen is where the cluster DNS listens; "" is the pod network's
	// tunnel address, port 53.
	DNSListen string
	// ResolvConf is the node's resolvers' file; "" finds it.
	ResolvConf string
	// PodNetwork is the node's side of the pod network; nil: pods use
	// the engine's default network, and reach no other node's.
	PodNetwork HostNetwork
	// TunnelMTU is the pods' network's MTU; zero is DefaultTunnelMTU.
	TunnelMTU int
	// NetResync is how often the pod network's routes are set again;
	// zero is 30s.
	NetResync time.Duration
	// MaxMicroVMs is how many micro-VMs the node runs at once, when its
	// engine has a VM runtime; 0: one per 256 MiB of its memory, at most
	// maxPods.
	MaxMicroVMs int64
	// PauseImage is the pods' sandbox image (default PauseImage).
	PauseImage string
	// Labels are put on the node, beside Kubernetes' own.
	Labels map[string]string
	// Logf logs; nil discards.
	Logf func(format string, args ...any)
	// IngressHTTP and IngressHTTPS are where the node serves Ingresses
	// of the built-in class; "" serves none.
	IngressHTTP, IngressHTTPS string
	// DialPod connects port-forwards to pods' ports; nil dials them at
	// their IPs.
	DialPod func(ctx context.Context, network, address string) (net.Conn, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// SyncPeriod is how often each pod is looked at (default 1s);
	// HeartbeatPeriod how often the lease is renewed (10s); StatusPeriod
	// how often the node's status is written (1m); BackoffBase the first
	// crash back-off (10s).
	SyncPeriod, HeartbeatPeriod, StatusPeriod, BackoffBase time.Duration
	// Events records the agent's events; nil: Events written through the
	// client, as the kubelet of NodeName.
	Events record.EventRecorder
}

func (o *Options) defaults() {
	if o.ClusterDomain == "" {
		o.ClusterDomain = clusterdns.DefaultDomain
	}
	if o.TunnelMTU == 0 {
		o.TunnelMTU = DefaultTunnelMTU
	}
	if o.NetResync == 0 {
		o.NetResync = netResync
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PauseImage == "" {
		o.PauseImage = PauseImage
	}
	if o.SyncPeriod == 0 {
		o.SyncPeriod = time.Second
	}
	if o.HeartbeatPeriod == 0 {
		o.HeartbeatPeriod = 10 * time.Second
	}
	if o.StatusPeriod == 0 {
		o.StatusPeriod = time.Minute
	}
	if o.BackoffBase == 0 {
		o.BackoffBase = 10 * time.Second
	}
}

// Agent runs a node's pods.
type Agent struct {
	opts    Options
	client  kubernetes.Interface
	engine  Engine
	objs    Objects
	nodeIP  atomic.Pointer[string]
	alloc   atomic.Pointer[corev1.ResourceList] // the node's allocatable, once known
	port    int32                               // the agent's server's
	vm      bool                                // the engine has a micro-VM runtime
	podNet  string                              // the engine network pods join, once it is up
	podCIDR netip.Prefix                        // its addresses
	dnsAddr netip.AddrPort                      // the cluster DNS's, once it serves
	pods    corelisters.PodLister

	mu      sync.Mutex
	workers map[types.UID]chan struct{} // each pod's wake-up
	pullMu  sync.Mutex                  // one image pull at a time
	usage   usageCache                  // /metrics/resource's last collection
	events  record.EventRecorder
}

// New is an agent for client's cluster, running pods on engine.
func New(client kubernetes.Interface, engine Engine, o Options) (*Agent, error) {
	o.defaults()
	if o.NodeName == "" {
		return nil, errors.New("agent: a node name is required")
	}
	a := &Agent{opts: o, client: client, engine: engine, objs: apiObjects{client: client, bundles: &bundleFeed{}},
		workers: map[types.UID]chan struct{}{}, events: discardEvents}
	ip := o.NodeIP
	if ip == "" {
		ip = primaryIP()
	}
	a.setNodeIP(ip)
	return a, nil
}

// hostIP is the node's address: NodeIP, or behind NAT its tunnel's.
func (a *Agent) hostIP() string { return *a.nodeIP.Load() }

func (a *Agent) setNodeIP(ip string) { a.nodeIP.Store(&ip) }

func (a *Agent) now() time.Time                  { return a.opts.Now() }
func (a *Agent) logf(format string, args ...any) { a.opts.Logf(format, args...) }

// Run registers the node and runs its pods until ctx ends.
func (a *Agent) Run(ctx context.Context) error {
	info, err := a.engine.Info(ctx)
	if err != nil {
		return fmt.Errorf("the sax engine: %w", err)
	}
	if a.opts.Listen != "" {
		if a.port, err = a.listen(ctx); err != nil {
			return fmt.Errorf("serve on %s: %w", a.opts.Listen, err)
		}
	}
	a.vm = info.VM
	defer a.startEvents(ctx)() // last: after the workers
	if err := a.register(ctx, info); err != nil {
		return fmt.Errorf("register node %s: %w", a.opts.NodeName, err)
	}
	if err := a.renewLease(ctx); err != nil {
		return fmt.Errorf("node lease: %w", err)
	}
	a.logf("node %s registered (%d CPUs, %d MiB, engine %s)", a.opts.NodeName, info.CPUs, info.Memory>>20, info.Version)
	go a.heartbeat(ctx, info)
	if err := a.startIngress(ctx); err != nil {
		return err
	}
	if a.opts.PodNetwork != nil {
		if err := a.startPodNetwork(ctx); err != nil {
			if ctx.Err() != nil {
				return nil // stopped while starting
			}
			return err
		}
		if err := a.startServices(ctx); err != nil {
			return err
		}
		if err := a.startPolicies(ctx); err != nil {
			return err
		}
	}
	f := informers.NewSharedInformerFactoryWithOptions(a.client, 0, informers.WithTweakListOptions(func(o *metav1.ListOptions) {
		o.FieldSelector = fields.OneTermEqualSelector("spec.nodeName", a.opts.NodeName).String()
	}))
	pi := f.Core().V1().Pods().Informer()
	a.pods = f.Core().V1().Pods().Lister()
	existing, err := a.engine.List(ctx)
	if err != nil {
		return fmt.Errorf("list the engine's containers: %w", err)
	}
	byPod := map[types.UID][]ContainerState{}
	for _, st := range existing {
		uid := types.UID(st.Labels[PodUIDLabel])
		byPod[uid] = append(byPod[uid], st)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wake := func(obj any) {
		if m := object(obj); m != nil {
			a.wake(ctx, &wg, m.GetUID(), m.GetNamespace()+"/"+m.GetName(), byPod)
		}
	}
	if _, err := pi.AddEventHandler(cache.ResourceEventHandlerFuncs{AddFunc: wake, UpdateFunc: func(_, o any) { wake(o) }, DeleteFunc: wake}); err != nil {
		return err
	}
	f.Start(ctx.Done())
	defer f.Shutdown()
	defer a.followTrustBundles(ctx)()
	if !cache.WaitForCacheSync(ctx.Done(), pi.HasSynced) {
		return nil // stopped while starting
	}
	wg.Go(func() { a.reclaim(ctx, 10*a.opts.SyncPeriod) })
	// containers of pods that are gone (deleted while the agent was down)
	for uid, states := range byPod {
		if !a.hasPod(uid) {
			a.wakeOrphan(ctx, &wg, uid, states)
		}
	}
	<-ctx.Done()
	return nil
}

// object is what a tombstone holds, or obj itself.
func object(obj any) metav1.Object {
	if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = t.Obj
	}
	m, _ := obj.(metav1.Object)
	return m
}

func (a *Agent) hasPod(uid types.UID) bool {
	pods, _ := a.pods.List(labelsEverything())
	for _, p := range pods {
		if p.UID == uid {
			return true
		}
	}
	return false
}

// wake runs the pod's worker, starting it if it isn't running.
func (a *Agent) wake(ctx context.Context, wg *sync.WaitGroup, uid types.UID, key string, adopt map[types.UID][]ContainerState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ch, ok := a.workers[uid]; ok {
		select {
		case ch <- struct{}{}:
		default:
		}
		return
	}
	ch := make(chan struct{}, 1)
	a.workers[uid] = ch
	w := newWorker(a, uid)
	w.adopt(adopt[uid])
	wg.Go(func() { a.runWorker(ctx, w, key, ch) })
}

// wakeOrphan removes the containers of a pod that is gone.
func (a *Agent) wakeOrphan(ctx context.Context, wg *sync.WaitGroup, uid types.UID, states []ContainerState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.workers[uid]; ok {
		return
	}
	ch := make(chan struct{}, 1)
	a.workers[uid] = ch
	w := newWorker(a, uid)
	w.adopt(states)
	a.logf("removing the containers of pod %s, which is gone", uid)
	wg.Go(func() { a.runWorker(ctx, w, "", ch) })
}

// runWorker syncs the pod every SyncPeriod and when woken, until it is
// gone and cleaned up.
func (a *Agent) runWorker(ctx context.Context, w *worker, key string, wake <-chan struct{}) {
	defer func() {
		a.mu.Lock()
		delete(a.workers, w.uid)
		a.mu.Unlock()
	}()
	t := time.NewTicker(a.opts.SyncPeriod)
	defer t.Stop()
	for {
		p := a.podFor(key, w.uid)
		done, err := w.sync(ctx, p)
		if err != nil && ctx.Err() == nil {
			a.logf("pod %s: %v", key, err)
		}
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-t.C:
		}
	}
}

// podFor is the pod by key from the cache, if it is still the one with
// uid.
func (a *Agent) podFor(key string, uid types.UID) *corev1.Pod {
	if key == "" {
		return nil
	}
	ns, name, _ := cache.SplitMetaNamespaceKey(key)
	p, err := a.pods.Pods(ns).Get(name)
	if err != nil || p.UID != uid {
		return nil
	}
	return p.DeepCopy()
}

var errNeverPull = errors.New("the image isn't on the node and its pull policy is Never")

// ensureImage pulls image as its pull policy says (calling pulling, if
// not nil, first), and is whether it pulled it.
func (a *Agent) ensureImage(ctx context.Context, image string, policy corev1.PullPolicy, pulling func()) (bool, error) {
	a.pullMu.Lock()
	defer a.pullMu.Unlock()
	if policy != corev1.PullAlways {
		have, err := a.engine.HasImage(ctx, image)
		if err != nil {
			return false, err
		}
		if have {
			return false, nil
		}
		if policy == corev1.PullNever {
			return false, errNeverPull
		}
	}
	if pulling != nil {
		pulling()
	}
	if err := a.engine.Pull(ctx, image); err != nil {
		return false, err
	}
	return true, nil
}

// probe is how c's probes run, in container id.
func (a *Agent) probe(id string, c *corev1.Container, podIP string) probeFunc {
	return probeVia(a.engine, id, c, podIP)
}

// grace is how long a pod's containers have to stop.
func (a *Agent) grace(p *corev1.Pod) time.Duration {
	if g := p.Spec.TerminationGracePeriodSeconds; g != nil {
		return time.Duration(*g) * time.Second
	}
	return corev1.DefaultTerminationGracePeriodSeconds * time.Second
}

// backoffFor is the wait before run attempt+1 of a crashing container:
// none for the first restart, then BackoffBase doubling to maxBackoff.
func (a *Agent) backoffFor(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	d := a.opts.BackoffBase << min(attempt-1, 16)
	return min(d, maxBackoff)
}

// finishDelete deletes the terminating pod, now that it has stopped.
func (a *Agent) finishDelete(ctx context.Context, p *corev1.Pod) error {
	zero := int64(0)
	uid := p.UID
	err := a.client.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{GracePeriodSeconds: &zero,
		Preconditions: &metav1.Preconditions{UID: &uid}})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// removeVolumes removes a gone pod's engine volumes: those labeled with
// its UID (it isn't known which it had).
func (a *Agent) removeVolumes(ctx context.Context, uid types.UID) error {
	if a.opts.DataDir != "" {
		if err := a.unmountMemory(uid); err != nil {
			return err
		}
		if err := os.RemoveAll(a.podDir(uid)); err != nil {
			return err
		}
	}
	return a.engine.RemovePodVolumes(ctx, string(uid))
}

func labelsEverything() labels.Selector { return labels.Everything() }

// apiObjects reads ConfigMaps and Secrets from the API server.
type apiObjects struct {
	client kubernetes.Interface
	// bundles are the ClusterTrustBundles, once Run follows them
	bundles *bundleFeed
}

func (o apiObjects) ConfigMap(ctx context.Context, ns, name string) (*corev1.ConfigMap, error) {
	return o.client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
}

func (o apiObjects) Secret(ctx context.Context, ns, name string) (*corev1.Secret, error) {
	return o.client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
}

func (o apiObjects) Services(ctx context.Context, ns string) ([]corev1.Service, error) {
	var out []corev1.Service
	for _, n := range dedupe([]string{ns, "default"}) {
		l, err := o.client.CoreV1().Services(n).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		out = append(out, l.Items...)
	}
	return out, nil
}

func (o apiObjects) ClaimVolume(ctx context.Context, ns, claim string) (*corev1.PersistentVolume, error) {
	pvc, err := o.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, claim, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if pvc.Spec.VolumeName == "" || pvc.Status.Phase != corev1.ClaimBound {
		return nil, fmt.Errorf("persistentvolumeclaim %s isn't bound yet", claim)
	}
	return o.client.CoreV1().PersistentVolumes().Get(ctx, pvc.Spec.VolumeName, metav1.GetOptions{})
}

func (o apiObjects) RuntimeHandler(ctx context.Context, class string) (string, error) {
	rc, err := o.client.NodeV1().RuntimeClasses().Get(ctx, class, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return rc.Handler, nil
}
