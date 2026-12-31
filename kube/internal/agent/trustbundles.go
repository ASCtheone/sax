package agent

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"sort"
	"sync"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
)

// clusterTrustBundles reads ClusterTrustBundles: an informer's lister.
type clusterTrustBundles interface {
	Get(name string) (*certificatesv1.ClusterTrustBundle, error)
	List(selector labels.Selector) ([]*certificatesv1.ClusterTrustBundle, error)
}

// trustBundleSource is Objects that has the cluster's ClusterTrustBundles
// (apiObjects, once the agent follows them).
type trustBundleSource interface {
	TrustBundles() (clusterTrustBundles, error)
}

// bundleFeed is the agent's ClusterTrustBundle informer, once started:
// one watch for every pod's clusterTrustBundle sources, as kubelet's.
type bundleFeed struct {
	mu     sync.Mutex
	lister clusterTrustBundles
	synced func() bool
}

func (b *bundleFeed) set(l clusterTrustBundles, synced func() bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lister, b.synced = l, synced
}

func (b *bundleFeed) get() (clusterTrustBundles, error) {
	if b == nil {
		return nil, errors.New("ClusterTrustBundles aren't followed")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.lister == nil:
		return nil, errors.New("ClusterTrustBundles aren't followed yet")
	case b.synced != nil && !b.synced():
		return nil, errors.New("ClusterTrustBundles aren't synced yet")
	}
	return b.lister, nil
}

// followTrustBundles starts the ClusterTrustBundle informer pods'
// sources read, if the agent reads the API server's objects; the
// returned func stops it.
func (a *Agent) followTrustBundles(ctx context.Context) func() {
	o, ok := a.objs.(apiObjects)
	if !ok || o.bundles == nil {
		return func() {}
	}
	f := informers.NewSharedInformerFactory(a.client, 0)
	ctbs := f.Certificates().V1().ClusterTrustBundles()
	inf := ctbs.Informer()
	o.bundles.set(ctbs.Lister(), inf.HasSynced)
	f.Start(ctx.Done())
	return f.Shutdown
}

// TrustBundles is the ClusterTrustBundles the agent follows.
func (o apiObjects) TrustBundles() (clusterTrustBundles, error) { return o.bundles.get() }

// trustAnchors is a clusterTrustBundle source's file, kubelet's way: the
// named bundle's certificates, or those of every bundle of the signer
// its selector matches (a nil selector matches none), each certificate
// once. A missing bundle, or none matching, is an error unless the
// source is optional: then the file is empty.
func trustAnchors(l clusterTrustBundles, src *corev1.ClusterTrustBundleProjection) ([]byte, error) {
	optional := src.Optional != nil && *src.Optional
	var found []*certificatesv1.ClusterTrustBundle
	switch {
	case src.Name != nil:
		b, err := l.Get(*src.Name)
		if apierrors.IsNotFound(err) && optional {
			return []byte{}, nil
		}
		if err != nil {
			return nil, fmt.Errorf("ClusterTrustBundle %s: %w", *src.Name, err)
		}
		found = append(found, b)
	case src.SignerName != nil:
		sel, err := metav1.LabelSelectorAsSelector(src.LabelSelector)
		if err != nil {
			return nil, fmt.Errorf("ClusterTrustBundles' label selector: %w", err)
		}
		all, err := l.List(sel)
		if err != nil {
			return nil, fmt.Errorf("ClusterTrustBundles: %w", err)
		}
		for _, b := range all {
			if b.Spec.SignerName == *src.SignerName {
				found = append(found, b)
			}
		}
		if len(found) == 0 {
			if optional {
				return []byte{}, nil
			}
			return nil, errors.New("combination of signerName and labelSelector matched zero ClusterTrustBundles")
		}
	default:
		return nil, errors.New("ClusterTrustBundle projection requires either name or signerName to be set")
	}
	return joinCertificates(found), nil
}

// joinCertificates is the bundles' certificates as PEM, each once, in a
// fixed order (so an unchanged set isn't written again).
func joinCertificates(bundles []*certificatesv1.ClusterTrustBundle) []byte {
	seen := map[string]bool{}
	var ders []string
	for _, b := range bundles {
		rest := []byte(b.Spec.TrustBundle)
		for {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if der := string(block.Bytes); !seen[der] {
				seen[der] = true
				ders = append(ders, der)
			}
		}
	}
	sort.Strings(ders)
	out := []byte{}
	for _, der := range ders {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(der)})...)
	}
	return out
}
