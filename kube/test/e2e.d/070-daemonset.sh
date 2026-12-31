# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 7. a DaemonSet runs a pod on every node and rolls a new image out
# node by node; rollout history and undo work on it
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: node-agent}
spec:
  selector: {matchLabels: {app: node-agent}}
  template:
    metadata: {labels: {app: node-agent}}
    spec:
      terminationGracePeriodSeconds: 2
      containers:
      - {name: c, image: mirror.gcr.io/library/busybox:1.36, command: [sleep, '3600']}
YAML
k rollout status ds/node-agent --timeout=180s >/dev/null || dump "the daemonset"
[ "$(k get pods -l app=node-agent --no-headers -o custom-columns=N:.spec.nodeName | sort | tr '\n' ' ')" = "node-1 node-2 node-3 " ] || dump "a daemon pod per node"
k set image ds/node-agent c=mirror.gcr.io/library/busybox:1.37 >/dev/null
k rollout status ds/node-agent --timeout=240s >/dev/null || dump "the daemonset's rollout"
k rollout history ds/node-agent | grep -q '^2 ' || dump "daemonset history"
k rollout undo ds/node-agent >/dev/null
k rollout status ds/node-agent --timeout=240s >/dev/null || dump "the daemonset's undo"
until_ok 60 "daemon pods back on busybox:1.36" "[ \"\$(kubectl --kubeconfig $kc get pods -l app=node-agent --no-headers -o custom-columns=I:.spec.containers[0].image | sort -u)\" = mirror.gcr.io/library/busybox:1.36 ]"
k delete ds node-agent >/dev/null
say "a daemonset on every node, rolled out and back"
