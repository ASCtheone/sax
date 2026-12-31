# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 12b. resource metrics and the autoscaler (before a node is lost):
# kubectl top lists the 3 nodes; an HPA on CPU (50% of a 50m request)
# scales a deployment up once its pod starts a busy loop
until_ok 90 "kubectl top node lists the 3 nodes" \
	"[ \"\$(kubectl --kubeconfig $kc top node --no-headers | grep -c '^node-[123] .*%')\" = 3 ]"
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: apps/v1
kind: Deployment
metadata: {name: hog}
spec:
  replicas: 1
  selector: {matchLabels: {app: hog}}
  template:
    metadata: {labels: {app: hog}}
    spec:
      containers:
      - name: hog
        image: mirror.gcr.io/library/busybox:1.37
        command: [sh, -c, 'until [ -e /tmp/go ]; do sleep 1; done; while :; do :; done']
        resources: {requests: {cpu: 50m}, limits: {cpu: 200m}}
YAML
k rollout status deploy/hog --timeout=120s >/dev/null || dump "hog's rollout"
# --cpu=50% from kubectl 1.34; --cpu-percent works in every version
k autoscale deploy hog --min=1 --max=3 --cpu-percent=50 >/dev/null || dump "kubectl autoscale"
until_ok 60 "the autoscaler reads hog's CPU" "kubectl --kubeconfig $kc get hpa hog --no-headers | grep -q 'cpu: [0-9]*%/50%'"
k exec deploy/hog -- touch /tmp/go || dump "start hog's busy loop"
until_ok 120 "hog scaled to 3" "[ \"\$(kubectl --kubeconfig $kc get deploy hog -o jsonpath='{.spec.replicas}')\" = 3 ]"
k top pod -l app=hog --no-headers | grep -q '^hog-' || dump "kubectl top pod"
k delete hpa hog >/dev/null
k delete deploy hog >/dev/null
say "kubectl top, and the autoscaler scaled hog to 3"
