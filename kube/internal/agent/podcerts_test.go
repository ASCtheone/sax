package agent

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

// certIssuer keeps PodCertificateRequests in memory; a test answers
// them as their signer would.
type certIssuer struct {
	*tokenObjects
	mu      sync.Mutex
	reqs    map[string]*certificatesv1.PodCertificateRequest
	n       int
	getErr  error
	uidsErr error
}

func newCertIssuer() *certIssuer {
	return &certIssuer{tokenObjects: &tokenObjects{now: time.Now}, reqs: map[string]*certificatesv1.PodCertificateRequest{}}
}

func (c *certIssuer) ObjectUIDs(_ context.Context, _, _, _ string) (types.UID, types.UID, error) {
	return "sa-uid", "node-uid", c.uidsErr
}

func (c *certIssuer) CreatePodCertificateRequest(_ context.Context, r *certificatesv1.PodCertificateRequest) (*certificatesv1.PodCertificateRequest, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	out := r.DeepCopy()
	out.Name = fmt.Sprintf("%s%d", r.GenerateName, c.n)
	c.reqs[out.Name] = out
	return out, nil
}

func (c *certIssuer) PodCertificateRequest(_ context.Context, ns, name string) (*certificatesv1.PodCertificateRequest, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.getErr != nil {
		return nil, c.getErr
	}
	if r := c.reqs[name]; r != nil {
		return r.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "podcertificaterequests"}, name)
}

// issue signs request name with a CA of its own: its stub's key, a
// chain of the leaf and the CA, refreshed at refresh.
func (c *certIssuer) issue(t *testing.T, name string, refresh time.Time) string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.reqs[name]
	csr, err := x509.ParseCertificateRequest(r.Spec.StubPKCS10Request)
	if err != nil {
		t.Fatal(err)
	}
	if err := csr.CheckSignature(); err != nil {
		t.Fatal(err)
	}
	leaf := fmt.Sprintf("leaf-%s", name)
	chain := "-----BEGIN CERTIFICATE-----\nHeader: x\n\n" + pemBody(leaf) + "-----END CERTIFICATE-----\n" + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("ca")}))
	r.Status = certificatesv1.PodCertificateRequestStatus{CertificateChain: chain, BeginRefreshAt: &metav1.Time{Time: refresh},
		Conditions: []metav1.Condition{{Type: certificatesv1.PodCertificateRequestConditionTypeIssued, Status: metav1.ConditionTrue}}}
	return leaf
}

func pemBody(s string) string {
	b := string(pem.EncodeToMemory(&pem.Block{Type: "X", Bytes: []byte(s)}))
	b = strings.TrimPrefix(b, "-----BEGIN X-----\n")
	return strings.TrimSuffix(b, "-----END X-----\n")
}

func (c *certIssuer) refuse(name, condition string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs[name].Status.Conditions = []metav1.Condition{{Type: condition, Status: metav1.ConditionTrue, Reason: "Policy", Message: "no"}}
}

func certPod() (*corev1.Pod, *corev1.PodCertificateProjection) {
	src := &corev1.PodCertificateProjection{SignerName: "e2e.example.com/s", KeyType: "ECDSAP256", CredentialBundlePath: "cred.pem",
		KeyPath: "key.pem", CertificateChainPath: "chain.pem", MaxExpirationSeconds: ptr.To[int32](3600), UserAnnotations: map[string]string{"a": "b"}}
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "pod-uid"},
		Spec: corev1.PodSpec{ServiceAccountName: "robot", NodeName: "n1", Volumes: []corev1.Volume{{Name: "tls",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{PodCertificate: src}}}}}}}}, src
}

func TestPodCertificateLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	iss := newCertIssuer()
	e := newFakeEngine()
	v := newVolumes(e, iss, nil)
	v.certs = newPodCerts(func() time.Time { return now })
	p, _ := certPod()
	ctx := context.Background()

	// the first sync asks, and the pod waits
	if err := v.ensure(ctx, p); err == nil || !strings.Contains(err.Error(), "isn't issued yet") {
		t.Fatalf("before issue: %v", err)
	}
	r := iss.reqs["req-1"]
	if r == nil || r.Spec.PodUID != "pod-uid" || r.Spec.ServiceAccountUID != "sa-uid" || r.Spec.NodeUID != "node-uid" || r.Spec.NodeName != "n1" ||
		*r.Spec.MaxExpirationSeconds != 3600 || r.Spec.UnverifiedUserAnnotations["a"] != "b" || r.OwnerReferences[0].UID != "pod-uid" {
		t.Fatalf("request %+v", r)
	}
	// still waiting: no second request
	if err := v.ensure(ctx, p); err == nil || iss.n != 1 {
		t.Fatalf("waiting: %v, %d requests", err, iss.n)
	}
	leaf := iss.issue(t, "req-1", now.Add(time.Hour))
	if err := v.ensure(ctx, p); err != nil {
		t.Fatal(err)
	}
	files := e.volumes[volumeName(p, "tls")].files
	key, chain, cred := files["key.pem"], files["chain.pem"], files["cred.pem"]
	if !strings.HasPrefix(key, "-----BEGIN PRIVATE KEY-----") || strings.Contains(chain, "Header") ||
		!strings.Contains(chain, pemBody(leaf)) || strings.Count(chain, "BEGIN CERTIFICATE") != 2 ||
		cred != strings.TrimSuffix(key, " 644")+chain {
		t.Fatalf("files %v", files)
	}
	block, _ := pem.Decode([]byte(key))
	if _, err := x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
		t.Fatal(err)
	}
	// at the refresh time, a new request; the old credential meanwhile
	now = now.Add(time.Hour)
	if err := v.ensure(ctx, p); err != nil || iss.n != 2 || e.volumes[volumeName(p, "tls")].files["key.pem"] != key {
		t.Fatalf("refresh: %v %d", err, iss.n)
	}
	iss.getErr = errors.New("unavailable") // the server away: still served
	if err := v.ensure(ctx, p); err != nil {
		t.Fatal(err)
	}
	iss.getErr = nil
	iss.issue(t, "req-2", now.Add(time.Hour))
	if err := v.ensure(ctx, p); err != nil || e.volumes[volumeName(p, "tls")].files["key.pem"] == key {
		t.Fatalf("refreshed: %v", err)
	}
	// a refusal is for good
	now = now.Add(time.Hour)
	if err := v.ensure(ctx, p); err != nil || iss.n != 3 {
		t.Fatalf("second refresh: %v %d", err, iss.n)
	}
	iss.refuse("req-3", certificatesv1.PodCertificateRequestConditionTypeDenied)
	for range 2 {
		if err := v.ensure(ctx, p); err == nil || !strings.Contains(err.Error(), "permanently denied") {
			t.Fatalf("denied: %v", err)
		}
	}
}

func TestPodCertificateRequestGone(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	iss := newCertIssuer()
	c := newPodCerts(func() time.Time { return now })
	p, src := certPod()
	ctx := context.Background()
	if _, _, err := c.credential(ctx, iss, p, "tls", 0, src); err == nil {
		t.Fatal("not issued")
	}
	delete(iss.reqs, "req-1")
	if _, _, err := c.credential(ctx, iss, p, "tls", 0, src); err == nil || iss.n != 1 {
		t.Fatalf("gone, but maybe a lagging cache: %v %d", err, iss.n)
	}
	now = now.Add(assumeDeletedAfter + time.Second)
	if _, _, err := c.credential(ctx, iss, p, "tls", 0, src); err == nil || iss.n != 2 {
		t.Fatalf("asked again: %v %d", err, iss.n)
	}
	iss.refuse("req-2", certificatesv1.PodCertificateRequestConditionTypeFailed)
	if _, _, err := c.credential(ctx, iss, p, "tls", 0, src); err == nil || !strings.Contains(err.Error(), "permanently failed") {
		t.Fatalf("failed: %v", err)
	}
	// another source: a server error while waiting is the pod's error
	iss.getErr = errors.New("unavailable")
	if _, _, err := c.credential(ctx, iss, p, "tls", 1, src); err == nil {
		t.Fatal("no error")
	}
	if _, _, err := c.credential(ctx, iss, p, "tls", 1, src); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("server error: %v", err)
	}
	// the UIDs can't be had: nothing asked
	iss.uidsErr = errors.New("no account")
	if _, _, err := c.credential(ctx, iss, p, "tls", 2, src); err == nil || !strings.Contains(err.Error(), "no account") {
		t.Fatalf("uids: %v", err)
	}
	// issued without certificates
	iss.uidsErr, iss.getErr = nil, nil
	if _, _, err := c.credential(ctx, iss, p, "tls", 3, src); err == nil {
		t.Fatal("not issued")
	}
	name := fmt.Sprintf("req-%d", iss.n)
	iss.reqs[name].Status.Conditions = []metav1.Condition{{Type: certificatesv1.PodCertificateRequestConditionTypeIssued}}
	if _, _, err := c.credential(ctx, iss, p, "tls", 3, src); err == nil || !strings.Contains(err.Error(), "without certificates") {
		t.Fatalf("empty chain: %v", err)
	}
}

func TestPodCertificateKeys(t *testing.T) {
	for _, kt := range []string{"RSA3072", "ECDSAP256", "ECDSAP384", "ECDSAP521", "ED25519"} {
		key, stub, err := newKeyAndStub(kt)
		if err != nil {
			t.Fatalf("%s: %v", kt, err)
		}
		csr, err := x509.ParseCertificateRequest(stub)
		if err != nil || csr.CheckSignature() != nil {
			t.Fatalf("%s: stub %v", kt, err)
		}
		if _, err := pemKey(key); err != nil {
			t.Fatalf("%s: %v", kt, err)
		}
	}
	if _, _, err := newKeyAndStub("DSA"); err == nil {
		t.Fatal("DSA")
	}
}

func TestRefreshTime(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	r := &certificatesv1.PodCertificateRequest{}
	if got := refreshTime(r, now); !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("none: %v", got)
	}
	r.Status.NotBefore, r.Status.NotAfter = &metav1.Time{Time: now}, &metav1.Time{Time: now.Add(4 * time.Hour)}
	if got := refreshTime(r, now); !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("half: %v", got)
	}
}

// TestAPIPodCertificates: the API server's objects as the issuer.
func TestAPIPodCertificates(t *testing.T) {
	ctx := context.Background()
	o := apiObjects{client: fake.NewClientset(
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "robot", Namespace: "team", UID: "sa-uid"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", UID: "node-uid"}})}
	sa, node, err := o.ObjectUIDs(ctx, "team", "robot", "n1")
	if err != nil || sa != "sa-uid" || node != "node-uid" {
		t.Fatalf("%s %s %v", sa, node, err)
	}
	if _, _, err := o.ObjectUIDs(ctx, "team", "nobody", "n1"); err == nil {
		t.Fatal("no account")
	}
	if _, _, err := o.ObjectUIDs(ctx, "team", "robot", "n9"); err == nil {
		t.Fatal("no node")
	}
	r := &certificatesv1.PodCertificateRequest{ObjectMeta: metav1.ObjectMeta{Name: "req-1", Namespace: "team"}}
	if _, err := o.CreatePodCertificateRequest(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got, err := o.PodCertificateRequest(ctx, "team", "req-1"); err != nil || got.Name != "req-1" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestPodCertificateNoIssuer(t *testing.T) {
	p, src := certPod()
	v := newVolumes(newFakeEngine(), &tokenObjects{now: time.Now}, nil)
	if _, err := v.podCertificateFiles(context.Background(), p, "tls", 0, src, nil); err == nil {
		t.Fatal("no issuer")
	}
	// the API server's objects are an issuer
	var _ podCertificateIssuer = apiObjects{}
}
