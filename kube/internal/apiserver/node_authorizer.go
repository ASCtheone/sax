package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/fields"

	saxingress "github.com/asc/sax/kube/internal/ingress"
	"github.com/asc/sax/kube/internal/pki"
)

// nodeOf is the node a user is, as Kubernetes' Node authorizer tells:
// system:node:NAME in system:nodes (a superuser is no node).
func nodeOf(u User) (string, bool) {
	node, ok := strings.CutPrefix(u.Name, pki.NodeUserPrefix)
	if !ok || node == "" || !slices.Contains(u.Groups, pki.NodesGroup) || slices.Contains(u.Groups, GroupMasters) {
		return "", false
	}
	return node, true
}

// nodeAuthorizer is Kubernetes' Node authorizer: a node reads only the
// secrets, config maps and claims of the pods bound to it, asks only for
// their accounts' tokens, writes only its own lease, and deletes only
// its own local volumes. Everything else a node does (its pods, every
// node, services and endpoints, ...) is left to RBAC's system:node role.
// It refuses outright what it tracks, so no RBAC grant widens a node.
type nodeAuthorizer struct {
	s     *Server
	graph *nodeGraph
}

// Tracked kinds, by resource.
var nodeTracked = map[string]int{"secrets": refSecret, "configmaps": refConfigMap, "persistentvolumeclaims": refClaim}

func (a *nodeAuthorizer) Authorize(_ context.Context, at Attributes) (Decision, string, error) {
	node, ok := nodeOf(at.User)
	if !ok || !at.ResourceRequest {
		return DecisionNoOpinion, "", nil
	}
	switch {
	case at.APIGroup == "" && at.Subres == "" && nodeTracked[at.Resource] != 0:
		return a.read(node, nodeTracked[at.Resource], at)
	case at.APIGroup == "" && at.Resource == "serviceaccounts" && at.Subres == "token":
		if at.Verb == "create" && a.graph.related(node, refServiceAccount, at.Namespace, at.Name) {
			return DecisionAllow, "Node: a token for an account of a pod on " + node, nil
		}
		return DecisionDeny, "Node: " + node + " runs no pod of this account", nil
	case at.APIGroup == coordinationv1.GroupName && at.Resource == "leases":
		return a.lease(node, at)
	case at.APIGroup == "" && at.Resource == "persistentvolumes" && at.Verb == "delete":
		return a.deleteVolume(node, at)
	}
	return DecisionNoOpinion, "", nil
}

// read lets a node get (or list and watch, by name) what its pods use.
func (a *nodeAuthorizer) read(node string, kind int, at Attributes) (Decision, string, error) {
	switch {
	case at.Verb != "get" && at.Verb != "list" && at.Verb != "watch":
		return DecisionDeny, "Node: a node may only read " + at.Resource, nil
	case at.Name == "":
		return DecisionDeny, "Node: a node may read " + at.Resource + " only by name", nil
	case kind == refSecret && at.Namespace == saxingress.ChallengeNamespace && at.Name == saxingress.ChallengeSecret:
		return DecisionAllow, "Node: the ACME challenges every node answers", nil
	case a.graph.related(node, kind, at.Namespace, at.Name):
		return DecisionAllow, "Node: used by a pod on " + node, nil
	}
	return DecisionDeny, fmt.Sprintf("Node: no relationship found between node %q and this object", node), nil
}

// lease lets a node keep its own lease (its heartbeat), no other.
func (a *nodeAuthorizer) lease(node string, at Attributes) (Decision, string, error) {
	switch {
	case !slices.Contains([]string{"get", "create", "update", "patch", "delete"}, at.Verb):
		return DecisionDeny, "Node: a node may not " + at.Verb + " leases", nil
	case at.Namespace != corev1.NamespaceNodeLease:
		return DecisionDeny, "Node: a node's lease is in " + corev1.NamespaceNodeLease, nil
	case at.Verb != "create" && at.Name != node: // a create's name: NodeRestriction
		return DecisionDeny, "Node: a node may only use its own lease", nil
	}
	return DecisionAllow, "Node: its own lease", nil
}

// deleteVolume lets a node delete a local volume of its own (its
// agent's reclaim of released local-path volumes).
func (a *nodeAuthorizer) deleteVolume(node string, at Attributes) (Decision, string, error) {
	obj, err := a.s.getStored(a.s.byGV[corev1.SchemeGroupVersion]["persistentvolumes"], "", at.Name)
	if err != nil {
		return DecisionDeny, "Node: no such volume", nil
	}
	if volumeNode(obj.(*corev1.PersistentVolume)) != node {
		return DecisionDeny, "Node: the volume is not " + node + "'s", nil
	}
	return DecisionAllow, "Node: its own local volume", nil
}

// chainAuthorizer asks each authorizer in turn; the first with an
// opinion decides.
type chainAuthorizer []Authorizer

func (c chainAuthorizer) Authorize(ctx context.Context, at Attributes) (Decision, string, error) {
	for _, a := range c {
		d, reason, err := a.Authorize(ctx, at)
		if d != DecisionNoOpinion || err != nil {
			return d, reason, err
		}
	}
	return DecisionNoOpinion, "", nil
}

// rbacOf is the RBAC authorizer in a, for rules reviews.
func rbacOf(a Authorizer) (*rbacAuthorizer, bool) {
	switch a := a.(type) {
	case *rbacAuthorizer:
		return a, true
	case chainAuthorizer:
		for _, x := range a {
			if r, ok := rbacOf(x); ok {
				return r, true
			}
		}
	}
	return nil, false
}

// selectedName is the name a list or watch selects with fieldSelector
// metadata.name=NAME, "" if none.
func selectedName(r *http.Request) string {
	sel, err := fields.ParseSelector(r.URL.Query().Get("fieldSelector"))
	if err != nil {
		return ""
	}
	name, _ := sel.RequiresExactMatch("metadata.name")
	return name
}

// enableNodeAuthorization puts the Node authorizer before RBAC's, and
// NodeRestriction among the admitters, following the pods and Ingresses
// until ctx ends.
func (s *Server) enableNodeAuthorization(ctx context.Context, rbacAuthz *rbacAuthorizer, logf func(string, ...any)) error {
	g := &nodeGraph{
		pods:      newObjectCache(s, s.byGV[corev1.SchemeGroupVersion]["pods"], logf),
		ingresses: newObjectCache(s, s.byGV[networkingv1.SchemeGroupVersion]["ingresses"], logf),
	}
	for _, c := range []*objectCache{g.pods, g.ingresses} {
		rev, err := c.list()
		if err != nil {
			return err
		}
		go c.follow(ctx, rev)
	}
	s.SetAuthorizer(chainAuthorizer{&nodeAuthorizer{s: s, graph: g}, rbacAuthz})
	s.AddAdmitter(nodeRestriction{})
	return nil
}
