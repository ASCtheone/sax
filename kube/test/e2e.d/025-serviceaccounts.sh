# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 2b. every namespace has a default service account, a new one too
until_ok 60 "default's service account" "kubectl --kubeconfig $kc get serviceaccount default -n default"
k create namespace sa-check >/dev/null
until_ok 60 "a new namespace's service account" "kubectl --kubeconfig $kc get serviceaccount default -n sa-check"
k delete namespace sa-check --wait=false >/dev/null
say "a default service account in every namespace"
