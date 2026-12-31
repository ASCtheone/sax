# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 15. sax k get and delete do what kubectl does
[ "$(sk get deploy web -o jsonpath='{.spec.replicas}')" = 6 ] || dump "sax k get"
sk delete -f /root/web.yaml >/dev/null || dump "sax k delete"
until_ok 120 "web's pods gone" "[ -z \"\$(kubectl --kubeconfig $kc get pods -l app=web -o name --field-selector spec.nodeName!=node-2)\" ]"
