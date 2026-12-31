package agent

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// podCertificateIssuer is what the agent asks for pods' podCertificate
// sources (apiObjects is one): the UIDs a request names, and the
// PodCertificateRequests themselves, which the source's signer answers.
type podCertificateIssuer interface {
	ObjectUIDs(ctx context.Context, ns, serviceAccount, node string) (saUID, nodeUID types.UID, err error)
	CreatePodCertificateRequest(ctx context.Context, r *certificatesv1.PodCertificateRequest) (*certificatesv1.PodCertificateRequest, error)
	PodCertificateRequest(ctx context.Context, ns, name string) (*certificatesv1.PodCertificateRequest, error)
}

// ObjectUIDs are the UIDs of a pod's service account and node.
func (o apiObjects) ObjectUIDs(ctx context.Context, ns, serviceAccount, node string) (types.UID, types.UID, error) {
	sa, err := o.client.CoreV1().ServiceAccounts(ns).Get(ctx, serviceAccount, metav1.GetOptions{})
	if err != nil {
		return "", "", fmt.Errorf("service account %s: %w", serviceAccount, err)
	}
	n, err := o.client.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		return "", "", fmt.Errorf("node %s: %w", node, err)
	}
	return sa.UID, n.UID, nil
}

func (o apiObjects) CreatePodCertificateRequest(ctx context.Context, r *certificatesv1.PodCertificateRequest) (*certificatesv1.PodCertificateRequest, error) {
	return o.client.CertificatesV1().PodCertificateRequests(r.Namespace).Create(ctx, r, metav1.CreateOptions{})
}

func (o apiObjects) PodCertificateRequest(ctx context.Context, ns, name string) (*certificatesv1.PodCertificateRequest, error) {
	return o.client.CertificatesV1().PodCertificateRequests(ns).Get(ctx, name, metav1.GetOptions{})
}

// assumeDeletedAfter is how long a request that can't be found is waited
// for (the API server's caches may lag) before asking again, kubelet's.
const assumeDeletedAfter = 10 * time.Minute

// podCert is one podCertificate source's credential, kubelet's states in
// one: the key and chain served (none until the first is issued), the
// request asked (a first or a refresh), or why it was refused for good.
type podCert struct {
	key, chain []byte
	refreshAt  time.Time

	pendingKey   []byte
	pending      string
	pendingSince time.Time

	refused error
}

// podCerts are a pod's podCertificate sources' credentials, by volume
// and source.
type podCerts struct {
	now func() time.Time
	mu  sync.Mutex
	by  map[string]*podCert
}

func newPodCerts(now func() time.Time) *podCerts {
	return &podCerts{now: now, by: map[string]*podCert{}}
}

// credential is the key and certificate chain of p's source idx of
// volume vol: asked for once, then served until the signer's refresh
// time, when a new one is asked for (the old served till it's issued).
// Until the first is issued it is an error, and the pod waits.
func (c *podCerts) credential(ctx context.Context, iss podCertificateIssuer, p *corev1.Pod, vol string, idx int, src *corev1.PodCertificateProjection) ([]byte, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := fmt.Sprintf("%s/%d", vol, idx)
	st := c.by[k]
	if st == nil {
		st = &podCert{}
		c.by[k] = st
	}
	if st.refused != nil {
		return nil, nil, st.refused
	}
	if st.pending != "" {
		if err := c.check(ctx, iss, p, st); err != nil {
			return nil, nil, err
		}
	}
	due := st.key == nil || !c.now().Before(st.refreshAt)
	if due && st.pending == "" {
		if err := c.ask(ctx, iss, p, st, src); err != nil && st.key == nil {
			return nil, nil, err
		}
	}
	if st.key == nil {
		return nil, nil, fmt.Errorf("PodCertificateRequest %s/%s isn't issued yet", p.Namespace, st.pending)
	}
	return st.key, st.chain, nil
}

// check looks at the pending request: issued, refused, or still waiting.
func (c *podCerts) check(ctx context.Context, iss podCertificateIssuer, p *corev1.Pod, st *podCert) error {
	r, err := iss.PodCertificateRequest(ctx, p.Namespace, st.pending)
	if apierrors.IsNotFound(err) && c.now().Sub(st.pendingSince) > assumeDeletedAfter {
		st.pending, st.pendingKey = "", nil // gone: ask again
		return nil
	}
	if err != nil {
		if st.key != nil {
			return nil // keep serving the one there is
		}
		return fmt.Errorf("PodCertificateRequest %s: %w", st.pending, err)
	}
	for _, cond := range r.Status.Conditions {
		switch cond.Type {
		case certificatesv1.PodCertificateRequestConditionTypeDenied, certificatesv1.PodCertificateRequestConditionTypeFailed:
			st.refused = fmt.Errorf("PodCertificateRequest %s/%s was permanently %s: reason=%q message=%q",
				r.Namespace, r.Name, strings.ToLower(cond.Type), cond.Reason, cond.Message)
			return st.refused
		case certificatesv1.PodCertificateRequestConditionTypeIssued:
			chain := cleanChain([]byte(r.Status.CertificateChain))
			if len(chain) == 0 {
				return fmt.Errorf("PodCertificateRequest %s/%s is issued without certificates", r.Namespace, r.Name)
			}
			st.key, st.chain, st.pending, st.pendingKey = st.pendingKey, chain, "", nil
			st.refreshAt = refreshTime(r, c.now())
			return nil
		}
	}
	return nil
}

// refreshTime is when the signer asks for a new certificate; with none,
// when half its life is gone.
func refreshTime(r *certificatesv1.PodCertificateRequest, now time.Time) time.Time {
	if t := r.Status.BeginRefreshAt; t != nil {
		return t.Time
	}
	if r.Status.NotBefore != nil && r.Status.NotAfter != nil {
		return r.Status.NotBefore.Add(r.Status.NotAfter.Sub(r.Status.NotBefore.Time) / 2)
	}
	return now.Add(time.Hour)
}

// ask makes a key and asks for its certificate.
func (c *podCerts) ask(ctx context.Context, iss podCertificateIssuer, p *corev1.Pod, st *podCert, src *corev1.PodCertificateProjection) error {
	saUID, nodeUID, err := iss.ObjectUIDs(ctx, p.Namespace, p.Spec.ServiceAccountName, p.Spec.NodeName)
	if err != nil {
		return err
	}
	key, stub, err := newKeyAndStub(src.KeyType)
	if err != nil {
		return err
	}
	keyPEM, err := pemKey(key)
	if err != nil {
		return err
	}
	r := &certificatesv1.PodCertificateRequest{
		ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, GenerateName: "req-",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: p.Name, UID: p.UID}}},
		Spec: certificatesv1.PodCertificateRequestSpec{SignerName: src.SignerName, PodName: p.Name, PodUID: p.UID,
			ServiceAccountName: p.Spec.ServiceAccountName, ServiceAccountUID: saUID,
			NodeName: types.NodeName(p.Spec.NodeName), NodeUID: nodeUID, MaxExpirationSeconds: src.MaxExpirationSeconds,
			StubPKCS10Request: stub, UnverifiedUserAnnotations: src.UserAnnotations},
	}
	got, err := iss.CreatePodCertificateRequest(ctx, r)
	if err != nil {
		return fmt.Errorf("PodCertificateRequest for signer %s: %w", src.SignerName, err)
	}
	st.pending, st.pendingKey, st.pendingSince = got.Name, keyPEM, c.now()
	return nil
}

// newKeyAndStub makes a key of keyType and the stub PKCS#10 request
// that proves the node holds it.
func newKeyAndStub(keyType string) (crypto.Signer, []byte, error) {
	var key crypto.Signer
	var err error
	switch keyType {
	case "RSA3072":
		key, err = rsa.GenerateKey(rand.Reader, 3072)
	case "RSA4096":
		key, err = rsa.GenerateKey(rand.Reader, 4096)
	case "ECDSAP256":
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "ECDSAP384":
		key, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case "ECDSAP521":
		key, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	case "ED25519":
		_, key, err = ed25519.GenerateKey(rand.Reader)
	default:
		return nil, nil, fmt.Errorf("unknown key type %q", keyType)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("a %s key: %w", keyType, err)
	}
	stub, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return nil, nil, fmt.Errorf("the stub PKCS#10 request: %w", err)
	}
	return key, stub, nil
}

func pemKey(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("the key as PKCS#8: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// cleanChain is the chain's PEM blocks as CERTIFICATE blocks, without
// headers or anything between them.
func cleanChain(in []byte) []byte {
	var out bytes.Buffer
	for rest := in; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return out.Bytes()
		}
		out.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.Bytes}))
	}
}

// podCertificateFiles are a podCertificate source's files: the key and
// chain together, and either alone, where it says.
func (v *volumes) podCertificateFiles(ctx context.Context, p *corev1.Pod, vol string, idx int, src *corev1.PodCertificateProjection, mode *int32) (map[string]file, error) {
	iss, ok := v.objs.(podCertificateIssuer)
	if !ok {
		return nil, errors.New("pod certificates: no issuer")
	}
	if v.certs == nil {
		v.certs = newPodCerts(time.Now)
	}
	key, chain, err := v.certs.credential(ctx, iss, p, vol, idx, src)
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{}
	var items []corev1.KeyToPath
	for path, b := range map[string][]byte{src.CredentialBundlePath: append(append([]byte{}, key...), chain...), src.KeyPath: key, src.CertificateChainPath: chain} {
		if path != "" {
			data[path] = b
			items = append(items, corev1.KeyToPath{Key: path, Path: path})
		}
	}
	return volumeFiles(data, items, mode, false)
}
