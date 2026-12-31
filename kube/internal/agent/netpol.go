package agent

import (
	"context"
	"net/netip"
	"time"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/proxy"
)

// PolicyNetwork is a pod network that enforces NetworkPolicies: the
// node's policy rules, set whole each time.
type PolicyNetwork interface {
	Policies(ctx context.Context, t proxy.PolicyTables) error
}

// startPolicies keeps the node's NetworkPolicy rules, if its pod network
// enforces them: from every pod (peers are anywhere), namespace (their
// labels) and policy.
func (a *Agent) startPolicies(ctx context.Context) error {
	pn, ok := a.opts.PodNetwork.(PolicyNetwork)
	if !ok {
		return nil
	}
	f := informers.NewSharedInformerFactory(a.client, 0)
	pods, nss, nps := f.Core().V1().Pods(), f.Core().V1().Namespaces(), f.Networking().V1().NetworkPolicies()
	changed := make(chan struct{}, 1)
	poke := func(any) {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	h := cache.ResourceEventHandlerFuncs{AddFunc: poke, UpdateFunc: func(_, o any) { poke(o) }, DeleteFunc: poke}
	infs := []cache.SharedIndexInformer{pods.Informer(), nss.Informer(), nps.Informer()}
	for _, i := range infs {
		if _, err := i.AddEventHandler(h); err != nil {
			return err
		}
	}
	f.Start(ctx.Done())
	sync := func() error {
		all, err1 := pods.Lister().List(labels.Everything())
		namespaces, err2 := nss.Lister().List(labels.Everything())
		policies, err3 := nps.Lister().List(labels.Everything())
		if err1 != nil || err2 != nil || err3 != nil {
			return nil // the caches' errors; the next change or tick retries
		}
		return pn.Policies(ctx, proxy.PolicyRules(policies, all, namespaces, a.policyNode()))
	}
	go func() {
		defer f.Shutdown()
		synced := make([]cache.InformerSynced, 0, len(infs))
		for _, i := range infs {
			synced = append(synced, i.HasSynced)
		}
		if !cache.WaitForCacheSync(ctx.Done(), synced...) {
			return
		}
		a.keepSynced(ctx, changed, "network policy rules", sync)
	}()
	return nil
}

// keepSynced runs sync on every change and every NetResync, changes that
// come together applied together, until ctx ends.
func (a *Agent) keepSynced(ctx context.Context, changed <-chan struct{}, what string, sync func() error) {
	t := time.NewTicker(a.opts.NetResync)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-changed:
		}
		if err := sync(); err != nil && ctx.Err() == nil {
			a.logf("%s: %v (retrying)", what, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.opts.NetResync / 100):
		}
	}
}

// policyNode is the node, for its policy rules. Its own addresses (its
// IP, its tunnel's, its pods' gateway) are where the agent's probes come
// from: they reach its pods whatever the policies, as in Kubernetes.
func (a *Agent) policyNode() proxy.PolicyNode {
	n := proxy.PolicyNode{Name: a.opts.NodeName, DNS: a.dnsAddr}
	if ip, err := netip.ParseAddr(a.hostIP()); err == nil {
		n.Own = append(n.Own, ip)
	}
	if a.podCIDR.IsValid() {
		tun := TunnelAddr(a.podCIDR)
		if len(n.Own) == 0 || n.Own[0] != tun {
			n.Own = append(n.Own, tun)
		}
		n.Own = append(n.Own, tun.Next())
	}
	return n
}
