package rbac

import (
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Labels of the bootstrap policy, as Kubernetes' (its roles carry
// BootstrappingLabel; a ClusterRole labelled AggregateLabelPrefix+
// "aggregate-to-view" adds its rules to view).
const (
	BootstrappingLabel   = "kubernetes.io/bootstrapping"
	AggregateLabelPrefix = "rbac.authorization.k8s.io/"
)

// Groups and roles. The node role is what nodes do cluster-wide; the
// Node authorizer allows what they do for their own pods. Service
// accounts read the issuer discovery documents, as kubeadm binds them.
const (
	NodesGroup           = "system:nodes"
	MastersGroup         = "system:masters"
	AuthenticatedGroup   = "system:authenticated"
	UnauthenticatedGroup = "system:unauthenticated"
	ServiceAccountsGroup = "system:serviceaccounts"
	NodeRole             = "system:node"
	IssuerDiscoveryRole  = "system:service-account-issuer-discovery"
)

var (
	read  = []string{"get", "list", "watch"}
	write = []string{"create", "delete", "deletecollection", "patch", "update"}
	all   = append(append([]string(nil), read...), write...)
)

func rules(verbs []string, group string, resources ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{Verbs: verbs, APIGroups: []string{group}, Resources: resources}
}

func paths(verbs []string, urls ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{Verbs: verbs, NonResourceURLs: urls}
}

func clusterRole(name string, labels map[string]string, r ...rbacv1.PolicyRule) rbacv1.ClusterRole {
	l := map[string]string{BootstrappingLabel: "rbac-defaults"}
	for k, v := range labels {
		l[k] = v
	}
	return rbacv1.ClusterRole{
		TypeMeta: metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l,
			Annotations: map[string]string{rbacv1.AutoUpdateAnnotationKey: "true"}},
		Rules: r,
	}
}

// aggregated is a role made of the roles labelled to aggregate to it.
func aggregated(name, to string, labels map[string]string) rbacv1.ClusterRole {
	r := clusterRole(name, labels)
	r.AggregationRule = &rbacv1.AggregationRule{ClusterRoleSelectors: []metav1.LabelSelector{
		{MatchLabels: map[string]string{AggregateLabelPrefix + to: "true"}}}}
	return r
}

func aggregateTo(to string) map[string]string {
	return map[string]string{AggregateLabelPrefix + to: "true"}
}

// ClusterRoles are the bootstrap roles, after Kubernetes' (a subset of
// its controllers' roles: sax k's controllers are a superuser).
func ClusterRoles() []rbacv1.ClusterRole {
	return []rbacv1.ClusterRole{
		clusterRole("cluster-admin", nil, rules([]string{"*"}, "*", "*"), paths([]string{"*"}, "*")),
		clusterRole("system:discovery", nil, paths([]string{"get"}, "/api", "/api/*", "/apis", "/apis/*",
			"/healthz", "/livez", "/openapi", "/openapi/*", "/readyz", "/version", "/version/")),
		clusterRole("system:public-info-viewer", nil, paths([]string{"get"}, "/healthz", "/livez", "/readyz", "/version", "/version/")),
		clusterRole("system:basic-user", nil,
			rules([]string{"create"}, "authorization.k8s.io", "selfsubjectaccessreviews", "selfsubjectrulesreviews"),
			rules([]string{"create"}, "authentication.k8s.io", "selfsubjectreviews")),
		aggregated("admin", "aggregate-to-admin", nil),
		aggregated("edit", "aggregate-to-edit", aggregateTo("aggregate-to-admin")),
		aggregated("view", "aggregate-to-view", aggregateTo("aggregate-to-edit")),
		clusterRole("system:aggregate-to-admin", aggregateTo("aggregate-to-admin"),
			rules([]string{"create"}, "authorization.k8s.io", "localsubjectaccessreviews"),
			rules(all, rbacv1.GroupName, "rolebindings", "roles")),
		clusterRole("system:aggregate-to-edit", aggregateTo("aggregate-to-edit"), editRules()...),
		clusterRole("system:aggregate-to-view", aggregateTo("aggregate-to-view"), viewRules()...),
		clusterRole(NodeRole, nil, nodeRules()...),
		clusterRole(IssuerDiscoveryRole, nil, paths([]string{"get"}, "/.well-known/openid-configuration",
			"/.well-known/openid-configuration/", "/openid/v1/jwks", "/openid/v1/jwks/")),
		clusterRole("system:auth-delegator", nil,
			rules([]string{"create"}, "authentication.k8s.io", "tokenreviews"),
			rules([]string{"create"}, "authorization.k8s.io", "subjectaccessreviews")),
	}
}

func viewRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		rules(read, "", "configmaps", "endpoints", "persistentvolumeclaims", "persistentvolumeclaims/status", "pods",
			"replicationcontrollers", "replicationcontrollers/scale", "serviceaccounts", "services", "services/status",
			"bindings", "events", "limitranges", "namespaces/status", "pods/log", "pods/status",
			"replicationcontrollers/status", "resourcequotas", "resourcequotas/status", "namespaces"),
		rules(read, "discovery.k8s.io", "endpointslices"),
		rules(read, "apps", "controllerrevisions", "daemonsets", "daemonsets/status", "deployments", "deployments/scale",
			"deployments/status", "replicasets", "replicasets/scale", "replicasets/status", "statefulsets",
			"statefulsets/scale", "statefulsets/status"),
		rules(read, "autoscaling", "horizontalpodautoscalers", "horizontalpodautoscalers/status"),
		rules(read, "batch", "cronjobs", "cronjobs/status", "jobs", "jobs/status"),
		rules(read, "policy", "poddisruptionbudgets", "poddisruptionbudgets/status"),
		rules(read, "networking.k8s.io", "ingresses", "ingresses/status", "networkpolicies"),
	}
}

func editRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		rules(read, "", "pods/attach", "pods/exec", "pods/portforward", "pods/proxy", "secrets", "services/proxy"),
		rules([]string{"impersonate"}, "", "serviceaccounts"),
		rules(write, "", "pods", "pods/attach", "pods/exec", "pods/portforward", "pods/proxy"),
		rules([]string{"create"}, "", "pods/eviction", "serviceaccounts/token"),
		rules(write, "", "configmaps", "events", "persistentvolumeclaims", "replicationcontrollers",
			"replicationcontrollers/scale", "secrets", "serviceaccounts", "services", "services/proxy"),
		rules(write, "apps", "daemonsets", "deployments", "deployments/rollback", "deployments/scale", "replicasets",
			"replicasets/scale", "statefulsets", "statefulsets/scale"),
		rules(write, "autoscaling", "horizontalpodautoscalers"),
		rules(write, "batch", "cronjobs", "jobs"),
		rules(write, "networking.k8s.io", "ingresses", "networkpolicies"),
		rules(write, "policy", "poddisruptionbudgets"),
	}
}

// nodeRules are what a node's agent does cluster-wide: nodes (writes to
// its own only, by NodeRestriction), the pods (as Kubernetes lets nodes
// list and watch them all; NetworkPolicy needs every pod) and their
// status, volumes (its reclaim of local volumes lists them), events
// (in any namespace, as kubelets write them; both APIs), and what
// its proxy, DNS, Ingress and network policies follow. What a node
// reads only for its own pods (secrets, config maps, claims, tokens)
// and its lease, the Node authorizer allows, not this role.
func nodeRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		rules([]string{"create", "get", "list", "watch", "patch", "update"}, "", "nodes"),
		rules([]string{"patch", "update"}, "", "nodes/status", "pods/status"),
		rules([]string{"get", "list", "watch", "delete"}, "", "pods"),
		rules(read, "", "services", "endpoints", "namespaces"),
		rules(read, "", "persistentvolumes"),
		rules([]string{"create", "patch", "update"}, "", "events"),
		rules([]string{"create", "patch", "update"}, "events.k8s.io", "events"),
		rules(read, "discovery.k8s.io", "endpointslices"),
		rules(read, "node.k8s.io", "runtimeclasses"),
		rules(read, "networking.k8s.io", "ingresses", "ingressclasses", "networkpolicies"),
		rules(read, "storage.k8s.io", "storageclasses"),
		// projected clusterTrustBundle and podCertificate sources
		rules(read, "certificates.k8s.io", "clustertrustbundles"),
		rules([]string{"create", "get", "list", "watch"}, "certificates.k8s.io", "podcertificaterequests"),
	}
}

func binding(name, role string, subjects ...rbacv1.Subject) rbacv1.ClusterRoleBinding {
	return rbacv1.ClusterRoleBinding{
		TypeMeta: metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRoleBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{BootstrappingLabel: "rbac-defaults"},
			Annotations: map[string]string{rbacv1.AutoUpdateAnnotationKey: "true"}},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
		Subjects: subjects,
	}
}

func group(name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: name}
}

// ClusterRoleBindings are the bootstrap bindings.
func ClusterRoleBindings() []rbacv1.ClusterRoleBinding {
	return []rbacv1.ClusterRoleBinding{
		binding("cluster-admin", "cluster-admin", group(MastersGroup)),
		binding("system:discovery", "system:discovery", group(AuthenticatedGroup)),
		binding("system:basic-user", "system:basic-user", group(AuthenticatedGroup)),
		binding("system:public-info-viewer", "system:public-info-viewer", group(AuthenticatedGroup), group(UnauthenticatedGroup)),
		binding(NodeRole, NodeRole, group(NodesGroup)),
		binding(IssuerDiscoveryRole, IssuerDiscoveryRole, group(ServiceAccountsGroup)),
	}
}
