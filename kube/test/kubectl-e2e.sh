#!/bin/sh
# Runs sax k server and drives it with a real kubectl: what it supports so
# far (Namespaces, ConfigMaps, Pods, Deployments and ReplicaSets: create,
# apply, patch, scale, get, watch, delete).
#   kube/test/kubectl-e2e.sh SAX_K_BINARY [WORKDIR]
set -eu
bin=${1:?usage: kubectl-e2e.sh SAX_K_BINARY [WORKDIR]}
work=${2:-$(mktemp -d)}
port=${PORT:-16443}
mkdir -p "$work"
"$bin" k server --listen "127.0.0.1:$port" --data-dir "$work/data" >"$work/server.log" 2>&1 &
pid=$!
trap 'kill $pid 2>/dev/null || true' EXIT
i=0
until "$bin" k kubeconfig --data-dir "$work/data" >"$work/kubeconfig" 2>/dev/null && curl -fsk "https://127.0.0.1:$port/readyz" >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -lt 50 ] || { cat "$work/server.log"; exit 1; }
	sleep 0.2
done
export KUBECONFIG="$work/kubeconfig"
fail() { echo "kubectl-e2e: $*" >&2; cat "$work/server.log" >&2; exit 1; }
check() { # check WANT CMD...: CMD's output contains WANT
	want=$1
	shift
	out=$("$@" 2>&1) || fail "$* failed: $out"
	case $out in *"$want"*) ;; *) fail "$*: want \"$want\" in: $out" ;; esac
}

check 'Server Version: v1.37.0-sax.' kubectl version
check kube-system kubectl get ns
check 'namespace/demo created' kubectl create ns demo
check 'configmap/app created' kubectl -n demo create configmap app --from-literal=a=1
cat >"$work/cm.yaml" <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: web
  namespace: demo
  labels: {tier: front}
data:
  index: hello
YAML
check 'configmap/web created' kubectl apply -f "$work/cm.yaml"
sed 's/hello/world/' "$work/cm.yaml" >"$work/cm2.yaml"
check 'configmap/web configured' kubectl apply -f "$work/cm2.yaml"
check 'configmap/web unchanged' kubectl apply -f "$work/cm2.yaml"
check world kubectl -n demo get cm web -o 'jsonpath={.data.index}'
check 'configmap/app patched' kubectl -n demo patch cm app -p '{"data":{"b":"2"}}'
check 'configmap/app patched' kubectl -n demo patch cm app --type=merge -p '{"data":{"a":null}}'
check 'configmap/app patched' kubectl -n demo patch cm app --type=json -p '[{"op":"add","path":"/data/c","value":"3"}]'
check '{"b":"2","c":"3"}' kubectl -n demo get cm app -o 'jsonpath={.data}'
check 'web    1' kubectl -n demo get cm -l tier=front
check 'unknown field "bogus"' sh -c "printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: s, namespace: demo}\nbogus: 1\n' | kubectl apply -f - 2>&1 || true"
check '(server dry run)' kubectl -n demo create cm dry --dry-run=server
check 'not found' sh -c 'kubectl -n demo get cm dry 2>&1 || true'
kubectl -n demo get cm -w --output-watch-events -o json >"$work/watch.txt" 2>&1 &
wpid=$!
sleep 1
kubectl -n demo create cm w >/dev/null
kubectl -n demo delete cm w >/dev/null
sleep 1
kill $wpid 2>/dev/null || true
check 'DELETED' cat "$work/watch.txt"
# workloads (no controllers or nodes yet: nothing runs)
check 'deployment.apps/web created' kubectl -n demo create deployment web --image=nginx:1.27 --replicas=2
check 'deployment.apps/web scaled' kubectl -n demo scale deploy web --replicas=3
check 'deployment.apps/web image updated' kubectl -n demo set image deploy/web nginx=nginx:1.28
check '3 3 nginx:1.28' kubectl -n demo get deploy web -o 'jsonpath={.spec.replicas} {.metadata.generation} {.spec.template.spec.containers[0].image}'
check 'pod/box created' kubectl -n demo run box --image=busybox -- sleep 3600
check 'Pending' kubectl -n demo get pod box
check 'deployment.apps/web' kubectl -n demo get all
check 'pod "box" deleted' kubectl -n demo delete pod box
check 'namespace "demo" deleted' kubectl delete ns demo
check 'No resources found' kubectl get cm -A
check 'forbidden' sh -c 'kubectl delete ns default 2>&1 || true'
echo "kubectl-e2e: ok"
