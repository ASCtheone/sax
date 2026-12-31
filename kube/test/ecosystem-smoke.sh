#!/bin/sh
# What the ecosystem does unchanged against a sax k cluster: helm installs
# a chart (helm create's, with its ServiceAccount, Deployment and Service)
# and Argo CD's install manifest applies (it needs CRDs: phase 3). Each
# check is reported, none fails the script.
#   kube/test/ecosystem-smoke.sh KUBECONFIG OUT
# Needs kubectl and helm. ARGOCD_VERSION picks Argo CD's release (stable).
set -u

kc=${1:?usage: ecosystem-smoke.sh KUBECONFIG OUT}
out=${2:?usage: ecosystem-smoke.sh KUBECONFIG OUT}
mkdir -p "$out"
report=$out/ecosystem.md
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export KUBECONFIG="$kc"

echo "| Check | Result |" >"$report"
echo "|---|---|" >>"$report"
# check NAME COMMAND...: one row of the report, with the output kept
check() {
	name=$1
	shift
	if "$@" >"$work/log" 2>&1; then
		echo "| $name | pass |" >>"$report"
	else
		echo "| $name | FAIL: $(tail -n 1 "$work/log" | tr '|' '/' | cut -c1-200) |" >>"$report"
	fi
	{ echo "== $name"; cat "$work/log"; } >>"$out/ecosystem.log"
}

if command -v helm >/dev/null; then
	helm create "$work/demo" >/dev/null
	check "helm install (helm create's chart)" helm install demo "$work/demo" --namespace helm-demo --create-namespace \
		--set image.repository=mirror.gcr.io/library/nginx --set image.tag=1.27 --wait --timeout 3m
	check "helm test" helm test demo --namespace helm-demo --timeout 2m
	check "helm upgrade (2 replicas)" helm upgrade demo "$work/demo" --namespace helm-demo \
		--set image.repository=mirror.gcr.io/library/nginx --set image.tag=1.27 --set replicaCount=2 --wait --timeout 3m
	check "helm uninstall" helm uninstall demo --namespace helm-demo --wait --timeout 2m
else
	echo "| helm | not installed |" >>"$report"
fi

argo=${ARGOCD_VERSION:-stable}
kubectl create namespace argocd >/dev/null 2>&1
check "Argo CD ($argo) install manifest applies" kubectl apply -n argocd --server-side=false \
	-f "https://raw.githubusercontent.com/argoproj/argo-cd/$argo/manifests/install.yaml"
check "Argo CD's server becomes available" kubectl -n argocd wait --for=condition=Available deployment/argocd-server --timeout=5m

cat "$report"
