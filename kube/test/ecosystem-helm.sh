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
# its webhook's configurations (k5.6). Without those (a post-renderer
# drops them), the CA injector (which watches them) and the startup check
# (which wants the webhook to mutate), the rest should work: a
# certificate issued
cert_manager() {
	set -- jetstack/cert-manager --version "$cm_version" --namespace cert-manager --create-namespace \
		--set crds.enabled=true --wait --timeout 5m
	check "cert-manager $cm_version: helm repo add" "" \
		helm repo add jetstack https://charts.jetstack.io --force-update || return 0
	if ! check "cert-manager $cm_version: install, with its webhooks" "$xfail_webhooks" \
		helm install cert-manager "$@"; then
		helm uninstall cert-manager --namespace cert-manager --wait >/dev/null 2>&1
		drop_webhooks >"$work/drop-webhooks"
		chmod +x "$work/drop-webhooks"
		check "cert-manager $cm_version: install, without its webhooks, CA injector and startup check" "" \
			helm install cert-manager "$@" --post-renderer "$work/drop-webhooks" \
			--set cainjector.enabled=false --set startupapicheck.enabled=false || return 0
	fi
	# (its controller first waits out the lease the first install took)
	check "cert-manager: a certificate request approved and signed" "" cert_manager_signs
	check "cert-manager: the certificate's Secret written" "$xfail_ssa: cert-manager applies its Secrets so" \
		cert_manager_writes
	kubectl delete namespace cm-test --wait=false >/dev/null 2>&1
	check "cert-manager: uninstall" "" helm uninstall cert-manager --namespace cert-manager --wait --timeout 3m
}

# drop_webhooks: a helm post-renderer that leaves out webhook configurations
drop_webhooks() {
	cat <<'EOF'
#!/bin/sh
exec python3 -c '
import re, sys
docs = re.split(r"(?m)^---[ \t]*$", sys.stdin.read())
keep = [d for d in docs if not re.search(r"(?m)^kind:[ \t]*(Mutating|Validating)WebhookConfiguration[ \t]*$", d)]
print("\n---\n".join(keep))
'
EOF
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
