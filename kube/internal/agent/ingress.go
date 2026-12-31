package agent

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/ingress"
)

// ingressController is the controller of the built-in ingress class
// (apiserver.IngressController; not imported, the agent doesn't depend
// on the API server).
const ingressController = "k.sax.dev/ingress"

// tlsRefresh is how often the Ingresses' TLS secrets are read again (a
// renewed certificate): a node may read secrets only by name, so it
// can't watch them all.
const tlsRefresh = 30 * time.Second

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
	svcs, slices := f.Core().V1().Services(), f.Discovery().V1().EndpointSlices()
	// the ACME challenges' secret alone, watched by its name
	cf := informers.NewSharedInformerFactoryWithOptions(a.client, 0, informers.WithNamespace(ingress.ChallengeNamespace),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) {
			o.FieldSelector = fields.OneTermEqualSelector("metadata.name", ingress.ChallengeSecret).String()
		}))
	challenges := cf.Core().V1().Secrets()
	changed := make(chan struct{}, 1)
	poke := func(any) {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	h := cache.ResourceEventHandlerFuncs{AddFunc: poke, UpdateFunc: func(_, o any) { poke(o) }, DeleteFunc: poke}
	informers := []cache.SharedIndexInformer{ings.Informer(), classes.Informer(), svcs.Informer(), slices.Informer(), challenges.Informer()}
	for _, i := range informers {
		if _, err := i.AddEventHandler(h); err != nil {
			return err
		}
	}
	f.Start(ctx.Done())
	cf.Start(ctx.Done())
	go func() {
		defer f.Shutdown()
		defer cf.Shutdown()
		synced := make([]cache.InformerSynced, len(informers))
		for i, inf := range informers {
			synced[i] = inf.HasSynced
		}
		if !cache.WaitForCacheSync(ctx.Done(), synced...) {
			return
		}
		srv.Serve(ctx, a.opts.IngressHTTP, a.opts.IngressHTTPS)
		tick := time.NewTicker(tlsRefresh)
		defer tick.Stop()
		for {
			o := ingress.Objects{}
			if s, err := challenges.Lister().Secrets(ingress.ChallengeNamespace).Get(ingress.ChallengeSecret); err == nil {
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
				tls := a.tlsSecrets(ctx, o.Ingresses)
				o.Secret = func(ns, name string) *corev1.Secret { return tls[ns+"/"+name] }
				srv.SetTable(ingress.Build(o, ingressController))
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			case <-tick.C:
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

// tlsSecrets are the Ingresses' TLS secrets by namespace/name (nil: none
// of type TLS), read one by one, as the Node authorizer allows.
func (a *Agent) tlsSecrets(ctx context.Context, ings []*networkingv1.Ingress) map[string]*corev1.Secret {
	out := map[string]*corev1.Secret{}
	for _, ing := range ings {
		for _, t := range ing.Spec.TLS {
			key := ing.Namespace + "/" + t.SecretName
			if _, done := out[key]; done || t.SecretName == "" {
				continue
			}
			s, err := a.client.CoreV1().Secrets(ing.Namespace).Get(ctx, t.SecretName, metav1.GetOptions{})
			if err != nil || s.Type != corev1.SecretTypeTLS {
				out[key] = nil
				continue
			}
			out[key] = s
		}
	}
	return out
}
