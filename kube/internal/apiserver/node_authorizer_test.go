package apiserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	saxingress "github.com/asc/sax/kube/internal/ingress"
)

func asNode(as func(string, ...string) http.Handler, name string) http.Handler {
	return as("system:node:"+name, "system:nodes")
}

// podUsing is a pod on node using secret s (a volume), config map cm
// (envFrom) and claim c.
func podUsing(name, node, s, cm, c string) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"nodeName": node,
		"volumes": []any{
			map[string]any{"name": "s", "secret": map[string]any{"secretName": s}},
			map[string]any{"name": "c", "persistentVolumeClaim": map[string]any{"claimName": c}},
		},
		"containers": []any{map[string]any{"name": "c", "image": "busybox",
			"envFrom": []any{map[string]any{"configMapRef": map[string]any{"name": cm}}}}}}}
}

func TestNodeAuthorizerGraph(t *testing.T) {
	_, admin, as := rbacServer(t)
	n1, n2 := asNode(as, "n1"), asNode(as, "n2")
	ns := "/api/v1/namespaces/default"
	for _, kind := range []string{"secrets", "configmaps"} {
		for _, name := range []string{"one", "two"} {
			expect(t, do(t, admin, http.MethodPost, ns+"/"+kind, map[string]any{"metadata": map[string]any{"name": name}}), 201, "")
		}
	}
	expect(t, do(t, admin, http.MethodPost, ns+"/pods", podUsing("p1", "n1", "one", "one", "claim-one")), 201, "")
	expect(t, do(t, admin, http.MethodPost, ns+"/pods", podUsing("p2", "n2", "two", "two", "claim-two")), 201, "")

	// a node reads what its pod uses, not another node's pod's
	expect(t, do(t, n1, http.MethodGet, ns+"/secrets/one", nil), 200, "")
	expect(t, do(t, n1, http.MethodGet, ns+"/configmaps/one", nil), 200, "")
	expect(t, do(t, n1, http.MethodGet, ns+"/secrets/two", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodGet, ns+"/configmaps/two", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n2, http.MethodGet, ns+"/secrets/two", nil), 200, "")
	// by name only, and read only
	expect(t, do(t, n1, http.MethodGet, ns+"/secrets", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodGet, ns+"/secrets?fieldSelector=metadata.name%3Done", nil), 200, "")
	expect(t, do(t, n1, http.MethodGet, ns+"/secrets?fieldSelector=metadata.name%3Dtwo", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodDelete, ns+"/secrets/one", nil), 403, metav1.StatusReasonForbidden)
	// claims: allowed, then NotFound (none made)
	expect(t, do(t, n1, http.MethodGet, ns+"/persistentvolumeclaims/claim-one", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, n1, http.MethodGet, ns+"/persistentvolumeclaims/claim-two", nil), 403, metav1.StatusReasonForbidden)

	// an Ingress's TLS secret every node serves, and the ACME challenges
	expect(t, do(t, admin, http.MethodPost, "/apis/networking.k8s.io/v1/namespaces/default/ingresses", map[string]any{
		"metadata": map[string]any{"name": "web"}, "spec": map[string]any{"tls": []any{map[string]any{"secretName": "two"}},
			"defaultBackend": map[string]any{"service": map[string]any{"name": "web", "port": map[string]any{"number": 80}}}}}), 201, "")
	eventuallyRBAC(t, "the ingress's secret", func() bool { return do(t, n1, http.MethodGet, ns+"/secrets/two", nil).Code == 200 })
	challenge := "/api/v1/namespaces/" + saxingress.ChallengeNamespace + "/secrets/" + saxingress.ChallengeSecret
	expect(t, do(t, n1, http.MethodGet, challenge, nil), 404, metav1.StatusReasonNotFound)

	// once its pod goes, the secret is out of reach
	expect(t, do(t, admin, http.MethodDelete, ns+"/pods/p1?gracePeriodSeconds=0", nil), 200, "")
	eventuallyRBAC(t, "p1's secret refused", func() bool { return do(t, n1, http.MethodGet, ns+"/secrets/one", nil).Code == 403 })
}

func TestNodeAuthorizerTokensLeasesVolumes(t *testing.T) {
	_, admin, as, _ := tokenServer(t)
	n1, n2 := asNode(as, "n1"), asNode(as, "n2")
	boundPod(t, admin, "web", "n1", "robot")
	// any token for the account of a pod on the node (nodeMayAsk then
	// binds it to the pod); none for another node
	expect(t, do(t, n2, http.MethodPost, robotToken, tokenRequest(map[string]any{})), 403, metav1.StatusReasonForbidden)

	leases := "/apis/coordination.k8s.io/v1/namespaces/kube-node-lease/leases"
	lease := func(name string) map[string]any { return map[string]any{"metadata": map[string]any{"name": name}} }
	expect(t, do(t, n1, http.MethodPost, leases, lease("n1")), 201, "")
	expect(t, do(t, n1, http.MethodGet, leases+"/n1", nil), 200, "")
	expect(t, do(t, n1, http.MethodPatch, leases+"/n1", `{"spec":{"holderIdentity":"n1"}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, n1, http.MethodPost, leases, lease("n2")), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n2, http.MethodGet, leases+"/n1", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodGet, leases, nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodPost, "/apis/coordination.k8s.io/v1/namespaces/default/leases", lease("n1")), 403, metav1.StatusReasonForbidden)

	// a node deletes its own local volumes alone
	pv := func(name, node string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{
			"capacity": map[string]any{"storage": "1Gi"}, "accessModes": []any{"ReadWriteOnce"},
			"hostPath": map[string]any{"path": "/tmp/" + name},
			"nodeAffinity": map[string]any{"required": map[string]any{"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{
				map[string]any{"key": corev1.LabelHostname, "operator": "In", "values": []any{node}}}}}}}}}
	}
	pvs := "/api/v1/persistentvolumes"
	expect(t, do(t, admin, http.MethodPost, pvs, pv("v1", "n1")), 201, "")
	expect(t, do(t, admin, http.MethodPost, pvs, pv("v2", "n2")), 201, "")
	expect(t, do(t, n1, http.MethodGet, pvs, nil), 200, "")
	expect(t, do(t, n1, http.MethodDelete, pvs+"/v2", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodDelete, pvs+"/nope", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodDelete, pvs+"/v1", nil), 200, "")
}

func TestNodeRestriction(t *testing.T) {
	_, admin, as := rbacServer(t)
	n1 := asNode(as, "n1")
	nodes := "/api/v1/nodes"
	node := func(name string, labels map[string]any) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name, "labels": labels}}
	}
	// its own node, no other; no restricted labels
	expect(t, do(t, n1, http.MethodPost, nodes, node("n2", nil)), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodPost, nodes, node("n1", map[string]any{"node-restriction.kubernetes.io/zone": "a"})), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodPost, nodes, node("n1", map[string]any{corev1.LabelHostname: "n1"})), 201, "")
	expect(t, do(t, admin, http.MethodPost, nodes, node("n2", nil)), 201, "")
	status := `{"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1/status", status, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n2/status", status, "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n2", `{"metadata":{"labels":{"a":"b"}}}`, "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)
	// labels: its own, yes; restricted ones and its hostname, no
	label := func(k, v string) string { return `{"metadata":{"labels":{"` + k + `":` + v + `}}}` }
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1", label("team", `"x"`), "Content-Type", mergePatch), 200, "")
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1", label("node-restriction.kubernetes.io/zone", `"a"`), "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1", label("a.node-restriction.kubernetes.io/zone", `"a"`), "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1", label(corev1.LabelHostname, `"other"`), "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1", label(corev1.LabelHostname, `null`), "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)
	// the admin sets a restricted label; the node keeps it, can't drop it
	expect(t, do(t, admin, http.MethodPatch, nodes+"/n1", label("node-restriction.kubernetes.io/zone", `"a"`), "Content-Type", mergePatch), 200, "")
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1", label("team", `"y"`), "Content-Type", mergePatch), 200, "")
	expect(t, do(t, n1, http.MethodPatch, nodes+"/n1", label("node-restriction.kubernetes.io/zone", `null`), "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)

	// pods: no creates; its own pods' status and deletes, no other's
	pods := "/api/v1/namespaces/default/pods"
	pod := func(name, node string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"nodeName": node,
			"containers": []any{map[string]any{"name": "c", "image": "busybox"}}}}
	}
	expect(t, do(t, n1, http.MethodPost, pods, pod("mine", "n1")), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, admin, http.MethodPost, pods, pod("mine", "n1")), 201, "")
	expect(t, do(t, admin, http.MethodPost, pods, pod("theirs", "n2")), 201, "")
	running := `{"status":{"phase":"Running"}}`
	expect(t, do(t, n1, http.MethodPatch, pods+"/mine/status", running, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, n1, http.MethodPatch, pods+"/theirs/status", running, "Content-Type", mergePatch), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodDelete, pods+"/theirs", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodDelete, pods+"/mine", nil), 200, "")
}

func TestNodeRestrictionDirect(t *testing.T) {
	nr := nodeRestriction{}
	if out, err := nr.Mutate(context.Background(), AdmissionRequest{}); out != nil || err != nil {
		t.Fatal("mutate")
	}
	n1 := User{Name: "system:node:n1", Groups: []string{"system:nodes"}}
	// a pod update other than status
	err := nr.Validate(context.Background(), AdmissionRequest{Operation: OpUpdate, User: n1,
		Resource: corev1.SchemeGroupVersion.WithResource("pods"), OldObject: &corev1.Pod{Spec: corev1.PodSpec{NodeName: "n1"}}})
	if err == nil || !strings.Contains(err.Error(), "status") {
		t.Fatalf("pod update: %v", err)
	}
	// a superuser named as a node is no node
	if _, ok := nodeOf(User{Name: "system:node:n1", Groups: []string{"system:nodes", GroupMasters}}); ok {
		t.Fatal("a superuser as a node")
	}
	if restrictedLabel("node-restriction.kubernetes.io") || !restrictedLabel("x.node-restriction.kubernetes.io/a") {
		t.Fatal("restrictedLabel")
	}
}

func TestChainAuthorizer(t *testing.T) {
	s, _, _ := rbacServer(t)
	if _, ok := rbacOf(s.authorizer); !ok {
		t.Fatal("no RBAC in the chain")
	}
	if _, ok := rbacOf(chainAuthorizer{}); ok {
		t.Fatal("RBAC in an empty chain")
	}
	if d, _, _ := (chainAuthorizer{}).Authorize(context.Background(), Attributes{}); d != DecisionNoOpinion {
		t.Fatal("an empty chain decided")
	}
	// a non-resource request is RBAC's
	d, _, _ := s.authorizer.Authorize(context.Background(), Attributes{User: User{Name: "system:node:n1",
		Groups: []string{"system:nodes", GroupAuthenticated}}, Verb: "get", Path: "/api"})
	if d != DecisionAllow {
		t.Fatalf("discovery for a node: %v", d)
	}
}
