package failover

import (
	"context"
	"net"
	"strconv"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// Follow keeps d at the servers the kubernetes service's EndpointSlice
// lists (the leader keeps it at the servers it reaches), until ctx ends.
func Follow(ctx context.Context, client kubernetes.Interface, d *Dialer, logf func(string, ...any)) {
	f := informers.NewSharedInformerFactoryWithOptions(client, 0, informers.WithNamespace(metav1.NamespaceDefault),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) {
			o.FieldSelector = fields.OneTermEqualSelector("metadata.name", "kubernetes").String()
		}))
	inf := f.Discovery().V1().EndpointSlices().Informer()
	update := func(obj any) {
		es, ok := obj.(*discoveryv1.EndpointSlice)
		if !ok || es.Name != "kubernetes" {
			return
		}
		if err := d.Set(SliceServers(es)); err != nil {
			logf("%v", err)
		}
	}
	_, _ = inf.AddEventHandler(cache.ResourceEventHandlerFuncs{AddFunc: update, UpdateFunc: func(_, obj any) { update(obj) }})
	f.Start(ctx.Done())
	<-ctx.Done()
	f.Shutdown()
}

// SliceServers is the ready servers an EndpointSlice of the kubernetes
// service lists, host:port.
func SliceServers(es *discoveryv1.EndpointSlice) []string {
	if len(es.Ports) == 0 || es.Ports[0].Port == nil {
		return nil
	}
	port := strconv.Itoa(int(*es.Ports[0].Port))
	var out []string
	for _, ep := range es.Endpoints {
		if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
			continue
		}
		for _, a := range ep.Addresses {
			out = append(out, net.JoinHostPort(a, port))
		}
	}
	return out
}
