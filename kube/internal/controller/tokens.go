package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

func init() {
	register(starter{name: "tokens", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		c, err := newTokenCleaner(client, f, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// tokenCleaner deletes the legacy token Secrets (kubernetes.io/
// service-account-token) of an account that is gone or was replaced, as
// Kubernetes' token controller does; the API server fills them.
type tokenCleaner struct {
	client  kubernetes.Interface
	sas     corelisters.ServiceAccountLister
	secrets corelisters.SecretLister
	*loop
}

func newTokenCleaner(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*tokenCleaner, error) {
	c := &tokenCleaner{client: client, sas: f.Core().V1().ServiceAccounts().Lister(), secrets: f.Core().V1().Secrets().Lister()}
	c.loop = newLoop("tokens", logf, c.sync)
	if _, err := f.Core().V1().ServiceAccounts().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		DeleteFunc: func(obj any) {
			if m := object(obj); m != nil {
				c.q.Add(m.GetNamespace() + "/" + m.GetName())
			}
		},
	}); err != nil {
		return nil, err
	}
	secret := func(obj any) {
		if s, ok := obj.(*corev1.Secret); ok && s.Type == corev1.SecretTypeServiceAccountToken {
			c.q.Add(s.Namespace + "/" + s.Annotations[corev1.ServiceAccountNameKey])
		}
	}
	_, err := f.Core().V1().Secrets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: secret, UpdateFunc: func(_, obj any) { secret(obj) },
	})
	return c, err
}

// sync deletes the token secrets of account key (namespace/name) that
// aren't its: all of them once it is gone.
func (c *tokenCleaner) sync(ctx context.Context, key string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		return err
	}
	uid := ""
	if sa, err := c.sas.ServiceAccounts(ns).Get(name); err == nil {
		uid = string(sa.UID)
	} else if !apierrors.IsNotFound(err) {
		return err
	} else if sa, err := c.client.CoreV1().ServiceAccounts(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
		uid = string(sa.UID) // the cache lags: it is there
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	secrets, err := c.secrets.Secrets(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	for _, s := range secrets {
		if s.Type != corev1.SecretTypeServiceAccountToken || s.Annotations[corev1.ServiceAccountNameKey] != name {
			continue
		}
		if have := s.Annotations[corev1.ServiceAccountUIDKey]; uid != "" && (have == "" || have == uid) {
			continue // its account's (or not filled yet)
		}
		pre := metav1.Preconditions{UID: &s.UID}
		err := c.client.CoreV1().Secrets(ns).Delete(ctx, s.Name, metav1.DeleteOptions{Preconditions: &pre})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete token secret %s/%s: %w", ns, s.Name, err)
		}
	}
	return nil
}
