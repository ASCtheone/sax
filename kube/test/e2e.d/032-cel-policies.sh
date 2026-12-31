# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 2c. CEL: a CRD's x-kubernetes-validations rule, made through node-1's
# server, refuses a bad object through node-3's; a ValidatingAdmissionPolicy
# and its binding, made through node-1's, refuse a deployment of too many
# replicas through every server (each follows them in the store)
for n in 2 3; do
	[ -s "$work/kubeconfig-$n" ] || on "$n" 'sax k kubeconfig' >"$work/kubeconfig-$n" || dump "node-$n's kubeconfig"
done
cat <<'YAML' | k apply -f - >/dev/null || dump "apply the CRD with a rule"
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: dials.example.com}
spec:
  group: example.com
  scope: Namespaced
  names: {plural: dials, kind: Dial}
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
            x-kubernetes-validations:
            - {rule: "self.min <= self.max", message: min is over max}
            properties:
              min: {type: integer, maximum: 100}
              max: {type: integer, maximum: 100}
YAML
k wait --for condition=established crd/dials.example.com --timeout=60s >/dev/null || dump "the dials CRD established"
until_ok 60 "dials on node-3's server" "kubectl --kubeconfig $work/kubeconfig-3 get --raw /apis/example.com/v1 | grep -q dials"
out=$(printf 'apiVersion: example.com/v1\nkind: Dial\nmetadata: {name: d1}\nspec: {min: 5, max: 2}\n' |
	kubectl --kubeconfig "$work/kubeconfig-3" apply -f - 2>&1 || true)
case $out in *"min is over max"*) ;; *) dump "the rule through node-3: got $out" ;; esac
printf 'apiVersion: example.com/v1\nkind: Dial\nmetadata: {name: d1}\nspec: {min: 1, max: 2}\n' |
	kubectl --kubeconfig "$work/kubeconfig-3" apply -f - >/dev/null || dump "a good dial through node-3"
cat <<'YAML' | k apply -f - >/dev/null || dump "apply the policy and binding"
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {name: max-replicas}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - {apiGroups: [apps], apiVersions: [v1], operations: [CREATE, UPDATE], resources: [deployments]}
  validations:
  - {expression: "object.spec.replicas <= 5", message: replicas must be no more than 5}
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata: {name: max-replicas}
spec:
  policyName: max-replicas
  validationActions: [Deny]
YAML
for kc_n in "$kc" "$work/kubeconfig-2" "$work/kubeconfig-3"; do
	until_ok 60 "the policy refuses through $kc_n" \
		"kubectl --kubeconfig $kc_n create deployment big --image=nginx --replicas=6 --dry-run=server 2>&1 | grep -q \"denied request: replicas must be no more than 5\""
done
kubectl --kubeconfig "$work/kubeconfig-2" create deployment fits --image=nginx --replicas=2 --dry-run=server >/dev/null ||
	dump "a deployment within the policy"
k delete validatingadmissionpolicybinding max-replicas >/dev/null || dump "delete the binding"
k delete validatingadmissionpolicy max-replicas >/dev/null || dump "delete the policy"
k delete crd dials.example.com >/dev/null || dump "delete the dials CRD"
say "a CRD rule and an admission policy enforced by all three servers"
