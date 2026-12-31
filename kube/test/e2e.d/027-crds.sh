# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 2c. a CRD applied through node-1's server is served by all three (each
# learns of it from the replicated store); an object of its kind made
# through one is read through the others; deleting the CRD deletes the
# object, and the kind goes from every server
for n in 2 3; do on "$n" 'sax k kubeconfig' >"$work/kubeconfig-$n" || dump "node-$n's kubeconfig"; done
cat <<'YAML' | k apply -f - >/dev/null || dump "apply the CRD"
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: gadgets.example.com}
spec:
  group: example.com
  scope: Namespaced
  names: {plural: gadgets, kind: Gadget}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec: {type: object, properties: {size: {type: string, default: small}}}
    additionalPrinterColumns:
    - {name: Size, type: string, jsonPath: .spec.size}
YAML
k wait --for condition=established crd/gadgets.example.com --timeout=60s >/dev/null || dump "the CRD established"
for n in 2 3; do
	until_ok 60 "gadgets on node-$n's server" "kubectl --kubeconfig $work/kubeconfig-$n get --raw /apis/example.com/v1 | grep -q gadgets"
done
printf 'apiVersion: example.com/v1\nkind: Gadget\nmetadata: {name: g1}\nspec: {}\n' |
	kubectl --kubeconfig "$work/kubeconfig-2" apply -f - >/dev/null || dump "a gadget through node-2's server"
for kc_n in "$kc" "$work/kubeconfig-3"; do
	[ "$(kubectl --kubeconfig "$kc_n" get gadget g1 -o jsonpath='{.spec.size}')" = small ] || dump "the gadget, defaulted, through $kc_n"
done
kubectl --kubeconfig "$work/kubeconfig-3" get gadgets | grep -q 'g1 *small' || dump "the gadgets' columns"
kubectl --kubeconfig "$work/kubeconfig-3" delete crd gadgets.example.com >/dev/null || dump "delete the CRD"
for kc_n in "$kc" "$work/kubeconfig-2" "$work/kubeconfig-3"; do
	until_ok 60 "the gadgets gone from $kc_n" "! kubectl --kubeconfig $kc_n get --raw /apis/example.com/v1 >/dev/null 2>&1"
done
say "a CRD served by all three servers, and deleted with its objects"
