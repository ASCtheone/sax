# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 5. logs (and following them), exec, scale, a rolling update
pod=$(k get pods -l variant=ctr --field-selector spec.nodeName=node-3 -o name | head -1)
sk logs "$pod" | grep -qx started || dump "sax k logs"
(timeout 5 kubectl --kubeconfig "$kc" logs -f "$pod" || true) | grep -qx started || dump "kubectl logs -f"
[ "$(sk exec "$pod" -- hostname)" = "${pod#pod/}" ] || dump "sax k exec"
[ "$(echo hostname | k exec -i "$pod" -- sh)" = "${pod#pod/}" ] || dump "kubectl exec -i"
k scale deploy/web --replicas 6 >/dev/null
k rollout status deploy/web --timeout=180s >/dev/null || dump "scale to 6"
k set image deploy/web web=mirror.gcr.io/library/busybox:1.36 >/dev/null
k rollout status deploy/web --timeout=300s || dump "the rolling update"
# the old pods go once their grace period ends (httpd ignores SIGTERM)
until_ok 90 "pods left on the old image" "[ \"\$(kubectl --kubeconfig $kc get pods -l variant=ctr --no-headers -o custom-columns=I:.spec.containers[0].image | sort -u)\" = mirror.gcr.io/library/busybox:1.36 ]"
say "logs, exec, scale and a rolling update"
