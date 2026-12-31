package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	certlisters "k8s.io/client-go/listers/certificates/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
)

func caPEM(t *testing.T, cn string) string {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func bundle(name, signer, pemData string, labels map[string]string) *certificatesv1.ClusterTrustBundle {
	return &certificatesv1.ClusterTrustBundle{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: certificatesv1.ClusterTrustBundleSpec{SignerName: signer, TrustBundle: pemData}}
}

// bundleLister is a lister over bundles in memory.
func bundleLister(t *testing.T, bundles ...*certificatesv1.ClusterTrustBundle) clusterTrustBundles {
	t.Helper()
	idx := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, b := range bundles {
		if err := idx.Add(b); err != nil {
			t.Fatal(err)
		}
	}
	return certlisters.NewClusterTrustBundleLister(idx)
}

func TestTrustAnchors(t *testing.T) {
	a, b, c := caPEM(t, "a"), caPEM(t, "b"), caPEM(t, "c")
	l := bundleLister(t,
		bundle("plain", "", a, nil),
		bundle("x.example.com:s:1", "x.example.com/s", b, map[string]string{"alive": "true"}),
		bundle("x.example.com:s:2", "x.example.com/s", c+a, map[string]string{"alive": "false"}),
		bundle("x.example.com:s:3", "x.example.com/s", b, map[string]string{"alive": "true"}), // b again
		bundle("y.example.com:t:1", "y.example.com/t", c, map[string]string{"alive": "true"}))
	signer := func(sel *metav1.LabelSelector, optional bool) *corev1.ClusterTrustBundleProjection {
		return &corev1.ClusterTrustBundleProjection{SignerName: ptr.To("x.example.com/s"), LabelSelector: sel, Optional: &optional, Path: "t"}
	}
	for name, tc := range map[string]struct {
		src     *corev1.ClusterTrustBundleProjection
		want    []string // the certificates; nil: an error
		wantErr string
	}{
		"by name":              {src: &corev1.ClusterTrustBundleProjection{Name: ptr.To("plain")}, want: []string{a}},
		"missing":              {src: &corev1.ClusterTrustBundleProjection{Name: ptr.To("nope")}, wantErr: "not found"},
		"missing, optional":    {src: &corev1.ClusterTrustBundleProjection{Name: ptr.To("nope"), Optional: ptr.To(true)}, want: []string{}},
		"by labels":            {src: signer(&metav1.LabelSelector{MatchLabels: map[string]string{"alive": "true"}}, false), want: []string{b}},
		"every one":            {src: signer(&metav1.LabelSelector{}, false), want: []string{a, b, c}},
		"nil selector":         {src: signer(nil, false), wantErr: "matched zero"},
		"nil selector, opt":    {src: signer(nil, true), want: []string{}},
		"no match":             {src: signer(&metav1.LabelSelector{MatchLabels: map[string]string{"alive": "unknown"}}, false), wantErr: "matched zero"},
		"bad selector":         {src: signer(&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: "Near"}}}, false), wantErr: "selector"},
		"neither name, signer": {src: &corev1.ClusterTrustBundleProjection{}, wantErr: "either name or signerName"},
	} {
		got, err := trustAnchors(l, tc.src)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: %v, want %q", name, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if n := strings.Count(string(got), "BEGIN CERTIFICATE"); n != len(tc.want) {
			t.Errorf("%s: %d certificates, want %d", name, n, len(tc.want))
		}
		for _, w := range tc.want {
			if !strings.Contains(string(got), w) {
				t.Errorf("%s: missing a certificate", name)
			}
		}
	}
	// the same bundles give the same file
	x, _ := trustAnchors(l, signer(&metav1.LabelSelector{}, false))
	y, _ := trustAnchors(l, signer(&metav1.LabelSelector{}, false))
	if string(x) != string(y) {
		t.Error("the order changed")
	}
}

func TestBundleFeed(t *testing.T) {
	var none *bundleFeed
	if _, err := none.get(); err == nil {
		t.Fatal("no feed")
	}
	f := &bundleFeed{}
	if _, err := f.get(); err == nil || !strings.Contains(err.Error(), "yet") {
		t.Fatalf("not started: %v", err)
	}
	synced := false
	f.set(bundleLister(t), func() bool { return synced })
	if _, err := f.get(); err == nil || !strings.Contains(err.Error(), "synced") {
		t.Fatalf("not synced: %v", err)
	}
	synced = true
	if _, err := f.get(); err != nil {
		t.Fatal(err)
	}
}

// TestFollowTrustBundles: the agent's informer serves pods' sources.
func TestFollowTrustBundles(t *testing.T) {
	ca := caPEM(t, "a")
	client := fake.NewClientset(bundle("plain", "", ca, nil))
	a, err := New(client, newFakeEngine(), Options{NodeName: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := a.followTrustBundles(ctx)
	defer stop() // after cancel: it waits for the informer to end
	defer cancel()
	src := a.objs.(trustBundleSource)
	deadline := time.Now().Add(10 * time.Second)
	for {
		l, err := src.TrustBundles()
		if err == nil {
			got, err := trustAnchors(l, &corev1.ClusterTrustBundleProjection{Name: ptr.To("plain")})
			if err != nil || string(got) != ca {
				t.Fatalf("%q %v", got, err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never synced: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// objects not the API server's: nothing to follow
	a.objs = &tokenObjects{}
	a.followTrustBundles(ctx)()
}

// TestProjectedTrustBundle: a pod's clusterTrustBundle source is a file
// of its volume, or keeps the pod waiting.
func TestProjectedTrustBundle(t *testing.T) {
	ca := caPEM(t, "a")
	feed := &bundleFeed{}
	feed.set(bundleLister(t, bundle("plain", "", ca, nil)), nil)
	objs := &bundleObjects{tokenObjects: &tokenObjects{now: time.Now}, feed: feed}
	e := newFakeEngine()
	v := newVolumes(e, objs, nil)
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "u"}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "ctb",
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
			{ClusterTrustBundle: &corev1.ClusterTrustBundleProjection{Name: ptr.To("plain"), Path: "trust-anchors.pem"}}}}}}}}}
	if err := v.ensure(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := e.volumes[volumeName(p, "ctb")].files["trust-anchors.pem"]; got != ca+" 644" {
		t.Fatalf("file %q", got)
	}
	p.Spec.Volumes[0].Projected.Sources[0].ClusterTrustBundle.Name = ptr.To("does-not-exist")
	if err := v.ensure(context.Background(), p); err == nil {
		t.Fatal("a missing bundle: the pod should wait")
	}
	// objects without bundles
	plain := newVolumes(newFakeEngine(), &tokenObjects{now: time.Now}, nil)
	if err := plain.ensure(context.Background(), p); err == nil || !strings.Contains(err.Error(), "no source") {
		t.Fatalf("no source: %v", err)
	}
	feedless := newVolumes(newFakeEngine(), &bundleObjects{tokenObjects: &tokenObjects{now: time.Now}, feed: &bundleFeed{}}, nil)
	if err := feedless.ensure(context.Background(), p); err == nil {
		t.Fatal("an unsynced feed: the pod should wait")
	}
}

type bundleObjects struct {
	*tokenObjects
	feed *bundleFeed
}

func (o *bundleObjects) TrustBundles() (clusterTrustBundles, error) { return o.feed.get() }
