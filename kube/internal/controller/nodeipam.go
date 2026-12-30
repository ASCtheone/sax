package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/netip"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// DefaultClusterCIDR is the pods' addresses, and NodeCIDRSize the prefix
// of each node's share: 256 nodes of 254 pods, as Flannel's defaults.
const (
	DefaultClusterCIDR  = "10.244.0.0/16"
	DefaultNodeCIDRSize = 24
)

// nodeIPAM gives each node its pod CIDR from the cluster's, as
// kube-controller-manager's node IPAM controller does.
type nodeIPAM struct {
	*loop
	client  kubernetes.Interface
	nodes   corelisters.NodeLister
	cluster netip.Prefix
	size    int
	mu      sync.Mutex
	given   map[string]netip.Prefix // what it set, before the cache has it
}

// CheckClusterCIDR checks a cluster CIDR and node CIDR size, as Run will.
func CheckClusterCIDR(cidr string, size int) error {
	_, err := parseClusterCIDR(cidr, size)
	return err
}

// parseClusterCIDR checks the cluster CIDR and the node prefix size.
func parseClusterCIDR(cidr string, size int) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("cluster CIDR %q: %w", cidr, err)
	}
	if !p.Addr().Is4() {
		return netip.Prefix{}, fmt.Errorf("cluster CIDR %s: only IPv4 is supported", cidr)
	}
	if p != p.Masked() {
		return netip.Prefix{}, fmt.Errorf("cluster CIDR %s isn't a network address (%s)", cidr, p.Masked())
	}
	if size < p.Bits() || size > 30 {
		return netip.Prefix{}, fmt.Errorf("node CIDR size /%d doesn't fit cluster CIDR %s (between /%d and /30)", size, cidr, p.Bits())
	}
	return p, nil
}

func newNodeIPAM(client kubernetes.Interface, f informers.SharedInformerFactory, cluster netip.Prefix, size int, logf Logf) (*nodeIPAM, error) {
	c := &nodeIPAM{client: client, nodes: f.Core().V1().Nodes().Lister(), cluster: cluster, size: size, given: map[string]netip.Prefix{}}
	c.loop = newLoop("node-ipam", logf, c.sync)
	_, err := f.Core().V1().Nodes().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.add,
		UpdateFunc: func(_, obj any) { c.add(obj) },
		DeleteFunc: func(obj any) {
			if key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj); err == nil {
				c.mu.Lock()
				delete(c.given, key)
				c.mu.Unlock()
			}
		},
	})
	return c, err
}

// sync gives the node a pod CIDR if it has none.
func (c *nodeIPAM) sync(ctx context.Context, name string) error {
	n, err := c.nodes.Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if n.Spec.PodCIDR != "" {
		return nil
	}
	cidr, err := c.free(name)
	if err != nil {
		return err
	}
	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"podCIDR": cidr.String(), "podCIDRs": []string{cidr.String()}}})
	if _, err := c.client.CoreV1().Nodes().Patch(ctx, name, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return err
	}
	c.mu.Lock()
	c.given[name] = cidr
	c.mu.Unlock()
	c.logf("node %s: pod CIDR %s", name, cidr)
	return nil
}

// free is the first node-sized subnet of the cluster's that no node has.
func (c *nodeIPAM) free(name string) (netip.Prefix, error) {
	used := map[netip.Prefix]bool{}
	nodes, err := c.nodes.List(labels.Everything())
	if err != nil {
		return netip.Prefix{}, err
	}
	for _, n := range nodes {
		for _, s := range append([]string{n.Spec.PodCIDR}, n.Spec.PodCIDRs...) {
			if p, err := netip.ParsePrefix(s); err == nil {
				used[p.Masked()] = true
			}
		}
	}
	c.mu.Lock()
	for node, p := range c.given {
		if node != name {
			used[p] = true
		}
	}
	c.mu.Unlock()
	count := 1 << (c.size - c.cluster.Bits())
	base := new(big.Int).SetBytes(c.cluster.Addr().AsSlice())
	step := new(big.Int).Lsh(big.NewInt(1), uint(32-c.size))
	for i := range count {
		a := new(big.Int).Add(base, new(big.Int).Mul(big.NewInt(int64(i)), step))
		b := a.FillBytes(make([]byte, 4))
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte(b)), c.size)
		if !used[p] {
			return p, nil
		}
	}
	return netip.Prefix{}, fmt.Errorf("no pod CIDR left in %s for node %s: all %d are taken", c.cluster, name, count)
}
