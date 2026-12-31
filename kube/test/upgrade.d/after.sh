# shellcheck shell=sh
# sourced by upgrade.sh, once every server and agent runs the new
# release: what was made on the old one is intact on every server, its
# pods untouched; the store reopens after another restart; and what the
# old release lacked works.

# 1. the objects, their data and the pods, through each server
for n in $nodes; do
	snapshot "$work/after-$n" "$work/kubeconfig-$n"
	for f in objects data stamp; do same "$work/before" "$work/after-$n" "$f"; done
done
same "$work/before" "$work/after-1" pods
say "every object intact on all 3 servers; the pods not restarted; the claim's data kept"

# 2. the store, written by the new release, reopens: node-1's server
# restarts once more and serves the same
on 1 'systemctl restart sax-k-server'
until_ok 120 "node-1's server back" "kubectl --kubeconfig $work/kubeconfig-1 get --raw /readyz"
snapshot "$work/again" "$work/kubeconfig-1"
for f in objects data; do same "$work/before" "$work/again" "$f"; done
for n in $nodes; do on "$n" 'sax k status' >/dev/null || dump "sax k status on node-$n"; done
say "the store reopens on the new release"

# 3. the Service, through every node, and the workloads still change:
# the Deployment scales up, its new pod answers too
for n in $nodes; do
	until_ok 30 "node port $np on node-$n" "curl -fsS -m 2 http://$(ip_of "$n"):$np/"
done
k -n upg scale deploy/web --replicas=4 >/dev/null
k -n upg rollout status deploy/web --timeout=180s >/dev/null || dump "web scaled to 4 on the new release"

# 4. what the old release lacked
until_ok 60 "events of the scale-up" "kubectl --kubeconfig $kc -n upg get events --field-selector reason=ScalingReplicaSet -o name | grep -q ."
k -n upg get events.v1.events.k8s.io -o name | grep -q . || dump "events.k8s.io/v1"
k get --raw /openapi/v3 | grep -q '"apis/apps/v1"' || dump "OpenAPI v3's index"
k get --raw /openapi/v3/apis/apps/v1 | grep -q '"openapi"' || dump "OpenAPI v3 for apps/v1"
[ "$has_crd" = 1 ] || make_crd
for n in $nodes; do
	[ "$(kubectl --kubeconfig "$work/kubeconfig-$n" -n upg get gadget g1 -o jsonpath='{.spec.size}')" = large ] ||
		dump "gadget g1 through node-$n's server"
done
[ "$has_rbac" = 1 ] || make_rbac
as_reader="--as=system:serviceaccount:upg:reader"
[ "$(k -n upg auth can-i get configmaps $as_reader)" = yes ] || dump "reader may read config maps"
[ "$(k -n upg auth can-i get secrets $as_reader 2>/dev/null || true)" = no ] || dump "reader may read secrets"
for n in $nodes; do
	on "$n" 'journalctl -u sax-k-agent --no-pager | grep -q "isn.t held to its own node"' && dump "node-$n's agent isn't held to its node"
done
say "new on the upgraded cluster: Events, OpenAPI v3, CRDs, RBAC, agents acting as their nodes"
