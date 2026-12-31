# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 10. drain node-3 under a disruption budget: its pods are evicted one at
# a time, web keeps its replicas available, then node-3 comes back
k create pdb web --selector=app=web,variant=ctr --max-unavailable=1 >/dev/null
until_ok 60 "web's budget counted" "[ \"\$(kubectl --kubeconfig $kc get pdb web -o jsonpath='{.status.expectedPods}')\" = 6 ]"
k drain node-3 --ignore-daemonsets --delete-emptydir-data --timeout=300s >"$work/drain" 2>&1 || { cat "$work/drain"; dump "drain node-3"; }
k get node node-3 --no-headers | grep -q SchedulingDisabled || dump "node-3 cordoned"
[ -z "$(k get pods -A --field-selector spec.nodeName=node-3 --no-headers -o custom-columns=D:.metadata.deletionTimestamp | grep '<none>')" ] || dump "pods left on node-3"
k rollout status deploy/web --timeout=180s >/dev/null || dump "web after the drain"
k uncordon node-3 >/dev/null
k delete pdb web >/dev/null
say "node-3 drained under a disruption budget and back"
