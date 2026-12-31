# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 14. lose node-2 (a server too): NotReady, its pods back on node-1 and
# node-3, the service still answering
docker stop "$(node 2)" >/dev/null
until_ok 90 "node-2 NotReady" "kubectl --kubeconfig $kc get node node-2 --no-headers | grep -q NotReady"
# (pods there stay Terminating: nothing is left to finish them)
until_ok 180 "node-2's pods replaced" "! kubectl --kubeconfig $kc get pods -l variant=ctr --field-selector spec.nodeName=node-2 --no-headers -o custom-columns=D:.metadata.deletionTimestamp | grep -q '<none>' && [ \"\$(kubectl --kubeconfig $kc get deploy web -o jsonpath='{.status.availableReplicas}')\" = 6 ]"
k exec client -- sh -c 'for i in $(seq 20); do wget -q -T 2 -O /dev/null http://web/ || exit 1; done' || dump "the service without node-2"
say "node-2 lost: its pods moved, the service kept answering"
