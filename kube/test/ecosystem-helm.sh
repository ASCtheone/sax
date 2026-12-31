# ecosystem-smoke.sh's helm charts (sourced: check, eventually, work,
# the versions and marks are its).

# helm create's chart: a ServiceAccount, a Deployment, a Service and a
# test pod
helm_create_chart() {
	helm create "$work/demo" >/dev/null
	set -- --namespace helm-demo --set image.repository=mirror.gcr.io/library/nginx --set image.tag=1.27
	check "helm create's chart: install" "" \
		helm install demo "$work/demo" "$@" --create-namespace --wait --timeout 3m || return 0
	check "helm create's chart: helm test" "" helm test demo --namespace helm-demo --timeout 2m
	check "helm create's chart: upgrade to 2 replicas" "" \
		helm upgrade demo "$work/demo" "$@" --set replicaCount=2 --wait --timeout 3m
	check "helm create's chart: rollback" "" helm rollback demo 1 --namespace helm-demo --wait --timeout 3m
	check "helm create's chart: uninstall" "" helm uninstall demo --namespace helm-demo --wait --timeout 2m
}

# cert-manager from its Helm repo: CRDs, RBAC, three deployments, and
# its webhook's configurations (k5.6), into which its CA injector writes
# the webhook's CA (it watches APIServices too); its startup check waits
# until the webhook answers. Then a certificate issued, and one its
# webhook refuses
cert_manager() {
	set -- jetstack/cert-manager --version "$cm_version" --namespace cert-manager --create-namespace \
		--set crds.enabled=true --wait --timeout 5m
	check "cert-manager $cm_version: helm repo add" "" \
		helm repo add jetstack https://charts.jetstack.io --force-update || return 0
	check "cert-manager $cm_version: install, with its webhooks" "" \
		helm install cert-manager "$@" || return 0
	check "cert-manager: a certificate request approved and signed" "" cert_manager_signs
	check "cert-manager: the certificate's Secret written" "" \
		cert_manager_writes
	check "cert-manager: its webhook refuses a certificate without names" "" \
		cert_manager_refuses
	kubectl delete namespace cm-test --wait=false >/dev/null 2>&1
	check "cert-manager: uninstall" "" helm uninstall cert-manager --namespace cert-manager --wait --timeout 3m
}

# cert_manager_refuses: the validating webhook (not the CRD's schema)
# refuses a certificate with no name to issue it for
cert_manager_refuses() {
	if kubectl apply -f - >"$work/refused" 2>&1 <<'EOF'; then
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: nameless, namespace: cm-test}
spec:
  secretName: nameless-tls
  issuerRef: {name: selfsigned, kind: Issuer}
EOF
		echo "created, not refused"
		return 1
	fi
	cat "$work/refused"
	grep -q 'admission webhook "webhook.cert-manager.io" denied' "$work/refused"
}

cert_manager_signs() {
	kubectl create namespace cm-test --dry-run=client -o yaml | kubectl apply -f - &&
		kubectl apply -f - <<'EOF' &&
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: selfsigned, namespace: cm-test}
spec: {selfSigned: {}}
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: demo, namespace: cm-test}
spec:
  secretName: demo-tls
  commonName: demo.example.com
  dnsNames: [demo.example.com]
  issuerRef: {name: selfsigned, kind: Issuer}
EOF
		eventually 240 sh -c 'kubectl -n cm-test get certificaterequests \
			-o jsonpath="{.items[*].status.conditions[?(@.type==\"Ready\")].status}" | grep -qw True'
}

cert_manager_writes() {
	kubectl -n cm-test wait --for=condition=Ready certificate/demo --timeout=1m &&
		kubectl -n cm-test get secret demo-tls -o jsonpath='{.data.tls\.crt}' | grep -q .
}

# A StatefulSet chart: one redis pod with a claim (the local-path class);
# what it saved is there again once its pod is replaced
redis_statefulset() {
	check "redis chart $redis_version (StatefulSet): install" "" \
		helm install redis "$redis_chart" --version "$redis_version" --namespace redis --create-namespace \
		--set auth.enabled=false --set persistence.size=1Gi --wait --timeout 5m || return 0
	check "redis: its claim bound" "" sh -c \
		'[ "$(kubectl -n redis get pvc -o jsonpath="{.items[*].status.phase}")" = Bound ]'
	check "redis: data kept when its pod is replaced" "" redis_keeps_data
	check "redis: uninstall" "" helm uninstall redis --namespace redis --wait --timeout 3m
}

redis_cli() { kubectl -n redis exec redis-0 -c redis -- redis-cli "$@"; }

# redis_says WANT ARGS...: redis-cli ARGS answers WANT (what it said, else)
redis_says() {
	want=$1
	shift
	said=$(redis_cli "$@") || return 1
	echo "redis-cli $*: $said"
	[ "$said" = "$want" ]
}

redis_keeps_data() {
	redis_says OK SET sax-k ecosystem &&
		redis_says OK SAVE && # into the claim's directory, as redis' own user
		kubectl -n redis delete pod redis-0 --wait=true --timeout=2m &&
		eventually 120 kubectl -n redis wait --for=condition=Ready pod/redis-0 --timeout=5s &&
		redis_says ecosystem GET sax-k
}
