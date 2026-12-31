# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 13. lose node-1's server: the other two carry on; every agent (node-1's
# talked to it) goes on through them and stays Ready past the grace
# period; kubectl on node-1 too; the kubernetes service drops it
on 1 'systemctl stop sax-k-server' || dump "stop node-1's server"
kc2="$work/kubeconfig-2"
on 2 'sax k kubeconfig' >"$kc2"
until_ok 60 "node-2's server ready" "kubectl --kubeconfig $kc2 get --raw /readyz"
sleep 30 # past the 20s grace period
[ "$(kubectl --kubeconfig "$kc2" get nodes --no-headers | grep -c ' Ready ')" = 3 ] || dump "nodes not Ready without node-1's server"
on 1 'sax k get nodes' >/dev/null || dump "sax k on node-1 without its server"
until_ok 60 "the kubernetes service without node-1" "[ \"\$(kubectl --kubeconfig $kc2 get endpointslice kubernetes -o jsonpath='{.endpoints[*].addresses[0]}' | wc -w)\" = 2 ]"
kubectl --kubeconfig "$kc2" scale deploy web --replicas=6 >/dev/null || dump "a write without node-1's server"
on 1 'systemctl start sax-k-server' || dump "start node-1's server"
until_ok 60 "node-1's server back" "kubectl --kubeconfig $kc get --raw /readyz"
say "node-1's server lost: the cluster, its agents and kubectl carried on"
