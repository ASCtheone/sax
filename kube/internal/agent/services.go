package agent

import (
	"context"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/proxy"
)

// startServices keeps the node's service rules: each service's cluster
// IP and node ports lead to its ready endpoints, anywhere in the cluster;
// and the node's pods' host ports to them.
func (a *Agent) startServices(ctx context.Context) error {
	f := informers.NewSharedInformerFactory(a.client, 0)
	svcs, slices := f.Core().V1().Services(), f.Discovery().V1().EndpointSlices()
	nf := informers.NewSharedInformerFactoryWithOptions(a.client, 0, informers.WithTweakListOptions(func(o *metav1.ListOptions) {
		o.FieldSelector = fields.OneTermEqualSelector("spec.nodeName", a.opts.NodeName).String()
	}))
	pods := nf.Core().V1().Pods()
	changed := make(chan struct{}, 1)
	poke := func(any) {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	h := cache.ResourceEventHandlerFuncs{AddFunc: poke, UpdateFunc: func(_, o any) { poke(o) }, DeleteFunc: poke}
	for _, i := range []cache.SharedIndexInformer{svcs.Informer(), slices.Informer(), pods.Informer()} {
		if _, err := i.AddEventHandler(h); err != nil {
			return err
		}
	}
	f.Start(ctx.Done())
	nf.Start(ctx.Done())
	if err := a.startDNS(ctx, svcs.Lister(), slices.Lister()); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		a.logf("%v: pods get the node's resolvers", err)
	}
	go func() {
		defer f.Shutdown()
		defer nf.Shutdown()
		if !cache.WaitForCacheSync(ctx.Done(), svcs.Informer().HasSynced, slices.Informer().HasSynced, pods.Informer().HasSynced) {
			return
		}
		t := time.NewTicker(a.opts.NetResync)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-changed:
			}
			all, err1 := svcs.Lister().List(labels.Everything())
			eps, err2 := slices.Lister().List(labels.Everything())
			local, err3 := pods.Lister().List(labels.Everything())
			if err1 != nil || err2 != nil || err3 != nil {
				continue
			}
			tables := proxy.Rules(all, eps, a.podCIDR, proxy.PodHostPorts(local)...)
			if err := a.opts.PodNetwork.Services(ctx, tables); err != nil && ctx.Err() == nil {
				a.logf("service rules: %v (retrying)", err)
			}
			// changes that come together, applied together
			select {
			case <-ctx.Done():
				return
			case <-time.After(a.opts.NetResync / 100):
			}
		}
	}()
	return nil
}
