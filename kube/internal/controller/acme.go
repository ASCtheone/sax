package controller

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	networkinglisters "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/ingress"
)

// LetsEncrypt is the ACME directory certificates come from by default.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

const (
	acmeAccountSecret = "sax-acme-account"
	// renewBefore is how long before it expires a certificate is renewed.
	renewBefore = 30 * 24 * time.Hour
	// recheck is how often a certificate is looked at, between changes.
	recheck = 12 * time.Hour
)

// ACME is where the ACME controller gets certificates.
type ACME struct {
	// Directory is the CA's directory URL; "" is LetsEncrypt.
	Directory string
	// Email is the account's contact, if any.
	Email string
	// Publish is how long a challenge's answer is given to reach every
	// node before the CA is asked to check it; zero is 3s.
	Publish time.Duration
}

// acmeCerts gets certificates for the TLS hosts of Ingresses annotated
// kubernetes.io/tls-acme: "true", over HTTP-01, into their TLS secrets,
// and renews them.
type acmeCerts struct {
	client kubernetes.Interface
	ings   networkinglisters.IngressLister
	conf   ACME
	now    func() time.Time
	logf   Logf
	*loop
}

func newACMECerts(client kubernetes.Interface, f informers.SharedInformerFactory, conf ACME, now func() time.Time, logf Logf) (*acmeCerts, error) {
	if conf.Directory == "" {
		conf.Directory = LetsEncrypt
	}
	if conf.Publish == 0 {
		conf.Publish = 3 * time.Second
	}
	c := &acmeCerts{client: client, ings: f.Networking().V1().Ingresses().Lister(), conf: conf, now: now, logf: logf}
	c.loop = newLoop("acme", logf, c.sync)
	one := func(obj any) {
		if ing, ok := obj.(*networkingv1.Ingress); ok && ing.Annotations[ingress.ACMEAnnotation] == "true" {
			c.q.Add(ing.Namespace + "/" + ing.Name)
		}
	}
	_, err := f.Networking().V1().Ingresses().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: one, UpdateFunc: func(_, obj any) { one(obj) },
	})
	return c, err
}

func (c *acmeCerts) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	ing, err := c.ings.Ingresses(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if ing.Annotations[ingress.ACMEAnnotation] != "true" || ing.DeletionTimestamp != nil {
		return nil
	}
	for _, t := range ing.Spec.TLS {
		hosts := slices.DeleteFunc(slices.Clone(t.Hosts), func(h string) bool { return strings.HasPrefix(h, "*") })
		if t.SecretName == "" || len(hosts) == 0 {
			continue // HTTP-01 can't prove a wildcard
		}
		if c.current(ctx, ns, t.SecretName, hosts) {
			continue
		}
		if err := c.obtain(ctx, ns, t.SecretName, hosts); err != nil {
			return fmt.Errorf("certificate for %s: %w", strings.Join(hosts, ","), err)
		}
	}
	c.q.AddAfter(k, recheck)
	return nil
}

// current is whether the secret holds a certificate for hosts that
// isn't due for renewal.
func (c *acmeCerts) current(ctx context.Context, ns, name string, hosts []string) bool {
	s, err := c.client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false
	}
	block, _ := pem.Decode(s.Data[corev1.TLSCertKey])
	if block == nil {
		return false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || c.now().Add(renewBefore).After(cert.NotAfter) {
		return false
	}
	for _, h := range hosts {
		if cert.VerifyHostname(h) != nil {
			return false
		}
	}
	return true
}

// obtain orders a certificate for hosts and stores it in the secret.
func (c *acmeCerts) obtain(ctx context.Context, ns, secret string, hosts []string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cl, err := c.account(ctx)
	if err != nil {
		return err
	}
	order, err := cl.AuthorizeOrder(ctx, acme.DomainIDs(hosts...))
	if err != nil {
		return fmt.Errorf("order: %w", err)
	}
	var tokens []string
	defer func() { c.unpublish(context.WithoutCancel(ctx), tokens) }()
	for _, u := range order.AuthzURLs {
		token, err := c.authorize(ctx, cl, u)
		if err != nil {
			return err
		}
		if token != "" {
			tokens = append(tokens, token)
		}
	}
	if order, err = cl.WaitOrder(ctx, order.URI); err != nil {
		return fmt.Errorf("order: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: hosts}, key)
	if err != nil {
		return err
	}
	ders, _, err := cl.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return fmt.Errorf("finalize: %w", err)
	}
	var chain []byte
	for _, der := range ders {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	data := map[string][]byte{corev1.TLSCertKey: chain, corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})}
	if err := c.store(ctx, ns, secret, data); err != nil {
		return err
	}
	c.logf("acme: certificate for %s in %s/%s", strings.Join(hosts, ","), ns, secret)
	return nil
}

// authorize proves one identifier over HTTP-01; the token it published,
// "" if the authorization was valid already.
func (c *acmeCerts) authorize(ctx context.Context, cl *acme.Client, url string) (string, error) {
	z, err := cl.GetAuthorization(ctx, url)
	if err != nil {
		return "", fmt.Errorf("authorization: %w", err)
	}
	if z.Status == acme.StatusValid {
		return "", nil
	}
	var ch *acme.Challenge
	for _, x := range z.Challenges {
		if x.Type == "http-01" {
			ch = x
		}
	}
	if ch == nil {
		return "", fmt.Errorf("%s: the CA offers no http-01 challenge", z.Identifier.Value)
	}
	auth, err := cl.HTTP01ChallengeResponse(ch.Token)
	if err != nil {
		return "", err
	}
	if err := c.publish(ctx, ch.Token, auth); err != nil {
		return "", err
	}
	select { // for the nodes' ingresses to have it
	case <-ctx.Done():
		return ch.Token, ctx.Err()
	case <-time.After(c.conf.Publish):
	}
	if _, err := cl.Accept(ctx, ch); err != nil {
		return ch.Token, fmt.Errorf("%s: accept: %w", z.Identifier.Value, err)
	}
	if _, err := cl.WaitAuthorization(ctx, z.URI); err != nil {
		return ch.Token, fmt.Errorf("%s: %w", z.Identifier.Value, err)
	}
	return ch.Token, nil
}

// account is the ACME client of the cluster's account, registered the
// first time; its key is kept in a kube-system secret.
func (c *acmeCerts) account(ctx context.Context) (*acme.Client, error) {
	secrets := c.client.CoreV1().Secrets(ingress.ChallengeNamespace)
	s, err := secrets.Get(ctx, acmeAccountSecret, metav1.GetOptions{})
	var key crypto.Signer
	switch {
	case err == nil:
		block, _ := pem.Decode(s.Data[corev1.TLSPrivateKeyKey])
		if block == nil {
			return nil, errors.New("the ACME account key isn't PEM")
		}
		if key, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
			return nil, fmt.Errorf("the ACME account key: %w", err)
		}
	case apierrors.IsNotFound(err):
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			return nil, err
		}
		s = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: acmeAccountSecret, Namespace: ingress.ChallengeNamespace},
			Data: map[string][]byte{corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})}}
		if _, err := secrets.Create(ctx, s, metav1.CreateOptions{}); err != nil {
			return nil, fmt.Errorf("store the ACME account key: %w", err)
		}
		key = k
	default:
		return nil, err
	}
	cl := &acme.Client{Key: key, DirectoryURL: c.conf.Directory, UserAgent: "sax-k"}
	var contact []string
	if c.conf.Email != "" {
		contact = []string{"mailto:" + c.conf.Email}
	}
	if _, err := cl.Register(ctx, &acme.Account{Contact: contact}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, fmt.Errorf("register with %s: %w", c.conf.Directory, err)
	}
	return cl, nil
}

// publish adds a challenge's answer to the secret the ingresses serve.
func (c *acmeCerts) publish(ctx context.Context, token, auth string) error {
	return c.editChallenges(ctx, func(d map[string][]byte) { d[token] = []byte(auth) })
}

func (c *acmeCerts) unpublish(ctx context.Context, tokens []string) {
	if len(tokens) == 0 {
		return
	}
	if err := c.editChallenges(ctx, func(d map[string][]byte) {
		for _, t := range tokens {
			delete(d, t)
		}
	}); err != nil {
		c.logf("acme: remove challenges: %v", err)
	}
}

func (c *acmeCerts) editChallenges(ctx context.Context, edit func(map[string][]byte)) error {
	secrets := c.client.CoreV1().Secrets(ingress.ChallengeNamespace)
	for range 5 {
		s, err := secrets.Get(ctx, ingress.ChallengeSecret, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			s = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: ingress.ChallengeSecret, Namespace: ingress.ChallengeNamespace}, Data: map[string][]byte{}}
			edit(s.Data)
			if _, err = secrets.Create(ctx, s, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
				continue
			}
			return err
		} else if err != nil {
			return err
		}
		if s.Data == nil {
			s.Data = map[string][]byte{}
		}
		edit(s.Data)
		if _, err = secrets.Update(ctx, s, metav1.UpdateOptions{}); apierrors.IsConflict(err) {
			continue
		}
		return err
	}
	return errors.New("the challenge secret keeps changing")
}

// store writes the certificate into the TLS secret, replacing one there.
func (c *acmeCerts) store(ctx context.Context, ns, name string, data map[string][]byte) error {
	secrets := c.client.CoreV1().Secrets(ns)
	s, err := secrets.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		s = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Type: corev1.SecretTypeTLS, Data: data}
		_, err = secrets.Create(ctx, s, metav1.CreateOptions{})
	case err != nil:
	case s.Type != corev1.SecretTypeTLS:
		return fmt.Errorf("secret %s/%s is %s, not %s", ns, name, s.Type, corev1.SecretTypeTLS)
	default:
		s.Data = data
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("store the certificate in %s/%s: %w", ns, name, err)
	}
	return nil
}
