# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 2e. server-side apply across the servers: an object applied through
# node-1's server keeps its managedFields, another manager's apply through
# node-2's conflicts until it forces; a Deployment and a custom resource
# the same way, through node-3's
for n in 2 3; do
	[ -s "$work/kubeconfig-$n" ] || on "$n" 'sax k kubeconfig' >"$work/kubeconfig-$n" || dump "node-$n's kubeconfig"
done
k2() { kubectl --kubeconfig "$work/kubeconfig-2" "$@"; }
k3() { kubectl --kubeconfig "$work/kubeconfig-3" "$@"; }
k create namespace ssa >/dev/null || dump "the ssa namespace"
printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: owned, namespace: ssa}\ndata: {owner: kubectl}\n' >"$work/ssa-cm.yaml"
k apply --server-side -f "$work/ssa-cm.yaml" >/dev/null || dump "apply the ConfigMap server-side"
k2 -n ssa get cm owned -o yaml --show-managed-fields | grep -q 'manager: kubectl' || dump "the ConfigMap's managedFields through node-2"
sed 's/owner: kubectl/owner: other/' "$work/ssa-cm.yaml" >"$work/ssa-cm2.yaml"
k2 apply --server-side --field-manager=other -f "$work/ssa-cm2.yaml" 2>&1 | grep -q 'conflict with "kubectl"' ||
	dump "a conflicting apply through node-2"
k2 apply --server-side --field-manager=other --force-conflicts -f "$work/ssa-cm2.yaml" >/dev/null || dump "a forced apply through node-2"
[ "$(k3 -n ssa get cm owned -o 'jsonpath={.data.owner}')" = other ] || dump "the forced value through node-3"
cat >"$work/ssa-deploy.yaml" <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata: {name: ssa-web, namespace: ssa}
spec:
  replicas: 1
  selector: {matchLabels: {app: ssa-web}}
  template:
    metadata: {labels: {app: ssa-web}}
    spec: {containers: [{name: web, image: busybox, command: [sleep, "3600"]}]}
YAML
k3 apply --server-side -f "$work/ssa-deploy.yaml" >/dev/null || dump "apply the Deployment server-side"
sed 's/replicas: 1/replicas: 2/' "$work/ssa-deploy.yaml" >"$work/ssa-deploy2.yaml"
k apply --server-side --field-manager=scaler -f "$work/ssa-deploy2.yaml" 2>&1 | grep -q 'conflict with "kubectl"' ||
	dump "a conflicting Deployment apply"
k apply --server-side --field-manager=scaler --force-conflicts -f "$work/ssa-deploy2.yaml" >/dev/null || dump "a forced Deployment apply"
until_ok 120 "ssa-web's 2 replicas ready" "[ \"\$(kubectl --kubeconfig $kc -n ssa get deploy ssa-web -o 'jsonpath={.status.readyReplicas}')\" = 2 ]"
k -n ssa get deploy ssa-web -o 'jsonpath={.metadata.managedFields[*].subresource}' | grep -q status || dump "the controller's status manager"
cat <<'YAML' | k apply --server-side -f - >/dev/null || dump "apply the CRD server-side"
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: gizmos.example.com}
spec:
  group: example.com
  scope: Namespaced
  names: {plural: gizmos, kind: Gizmo}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
            properties:
              size: {type: string, default: small}
              ports:
                type: array
                x-kubernetes-list-type: map
                x-kubernetes-list-map-keys: [name]
                items: {type: object, required: [name], properties: {name: {type: string}, port: {type: integer}}}
YAML
k wait --for condition=established crd/gizmos.example.com --timeout=60s >/dev/null || dump "the gizmos CRD established"
until_ok 60 "gizmos on node-3's server" "kubectl --kubeconfig $work/kubeconfig-3 get --raw /apis/example.com/v1 | grep -q gizmos"
printf 'apiVersion: example.com/v1\nkind: Gizmo\nmetadata: {name: g, namespace: ssa}\nspec:\n  ports: [{name: http, port: 80}]\n' |
	k3 apply --server-side --field-manager=a -f - >/dev/null || dump "a gizmo applied by a"
printf 'apiVersion: example.com/v1\nkind: Gizmo\nmetadata: {name: g, namespace: ssa}\nspec:\n  ports: [{name: https, port: 443}]\n' |
	k2 apply --server-side --field-manager=b -f - >/dev/null || dump "a gizmo applied by b"
[ "$(k -n ssa get gizmo g -o 'jsonpath={.spec.size} {.spec.ports[*].name}')" = "small http https" ] || dump "the gizmo's ports merged by name"
k delete crd gizmos.example.com >/dev/null || dump "delete the gizmos CRD"
k delete namespace ssa --wait=false >/dev/null
say "server-side apply: managers, conflicts and force across the servers, for a custom resource too"
