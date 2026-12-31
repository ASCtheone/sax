# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 17. back the store up while it runs, change something, restore it: the
# change is gone, what came before is there, and the agents carry on.
# node-1 is then a control plane of one; node-3's server, left without a
# quorum, is not ready, and node-3's agent goes on through node-1's
on 1 "sax k backup /root/store.bak" >/dev/null || dump "sax k backup"
k create configmap after-backup --from-literal=a=1 >/dev/null
on 1 "systemctl stop sax-k-server && sax k restore /root/store.bak && systemctl start sax-k-server" >/dev/null || dump "sax k restore"
until_ok 60 "the server back after the restore" "kubectl --kubeconfig $kc get --raw /readyz"
! k get configmap after-backup >/dev/null 2>&1 || dump "a change after the backup survived the restore"
k get job count >/dev/null || dump "what came before the backup"
k run after-restore --image=mirror.gcr.io/library/busybox:1.36 --restart=Never --overrides='{"spec":{"nodeName":"node-1"}}' -- true >/dev/null
until_ok 120 "a pod runs after the restore" "[ \"\$(kubectl --kubeconfig $kc get pod after-restore -o jsonpath='{.status.phase}')\" = Succeeded ]"
[ "$(on 1 'sax k members' | grep -c ' https://')" = 1 ] || dump "a control plane of one after the restore"
sleep 30 # past the 20s grace period
until_ok 60 "node-3 Ready after the restore" "kubectl --kubeconfig $kc get node node-3 --no-headers | grep -q ' Ready '"
say "the store backed up and restored"
