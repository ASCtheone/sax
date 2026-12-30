package agent

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/ingress"
)

// ingressController is the controller of the built-in ingress class
// (apiserver.IngressController; not imported, the agent doesn't depend
// on the API server).
const ingressController = "k.sax.dev/ingress"

// startIngress serves the Ingresses of the built-in class on the node's
// ingress ports, routing to their services' ready endpoints; the table
// is rebuilt as they change.
func (a *Agent) startIngress(ctx context.Context) error {
	if a.opts.IngressHTTP == "" && a.opts.IngressHTTPS == "" {
		return nil
	}
	srv, err := ingress.NewServer(a.logf)
	if err != nil {
		return err
	}
	f := informers.NewSharedInformerFactory(a.client, 0)
	ings, classes := f.Networking().V1().Ingresses(), f.Networking().V1().IngressClasses()
	svcs, slices, secrets := f.Core().V1().Services(), f.Discovery().V1().EndpointSlices(), f.Core().V1().Secrets()
	changed := make(chan struct{}, 1)
	poke := func(any) {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	h := cache.ResourceEventHandlerFuncs{AddFunc: poke, UpdateFunc: func(_, o any) { poke(o) }, DeleteFunc: poke}
	informers := []cache.SharedIndexInformer{ings.Informer(), classes.Informer(), svcs.Informer(), slices.Informer(), secrets.Informer()}
	for _, i := range informers {
		if _, err := i.AddEventHandler(h); err != nil {
			return err
		}
	}
	f.Start(ctx.Done())
	go func() {
		defer f.Shutdown()
		synced := make([]cache.InformerSynced, len(informers))
		for i, inf := range informers {
			synced[i] = inf.HasSynced
		}
		if !cache.WaitForCacheSync(ctx.Done(), synced...) {
			return
		}
		srv.Serve(ctx, a.opts.IngressHTTP, a.opts.IngressHTTPS)
		for {
			o := ingress.Objects{Secret: func(ns, name string) *corev1.Secret {
				s, err := secrets.Lister().Secrets(ns).Get(name)
				if err != nil || s.Type != corev1.SecretTypeTLS {
					return nil
				}
				return s
			}}
			if s, err := secrets.Lister().Secrets(ingress.ChallengeNamespace).Get(ingress.ChallengeSecret); err == nil {
				o.Challenges = map[string]string{}
				for token, auth := range s.Data {
					o.Challenges[token] = string(auth)
				}
			}
			var errs [4]error
			o.Ingresses, errs[0] = ings.Lister().List(labels.Everything())
			o.Classes, errs[1] = classes.Lister().List(labels.Everything())
			o.Services, errs[2] = svcs.Lister().List(labels.Everything())
			o.Slices, errs[3] = slices.Lister().List(labels.Everything())
			if errs == [4]error{} {
				srv.SetTable(ingress.Build(o, ingressController))
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
			// changes that come together, applied together
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	return nil
}
