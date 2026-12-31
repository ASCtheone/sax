# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 2e. admission webhooks: the test webhook (kube/test/webhook, built here
# and run from node-2's disk in a busybox pod there) behind a Service,
# with a certificate made here for admit.default.svc; every server calls
# it at its pod's IP (over WireGuard from node-1 and node-3), so through
# each, a ConfigMap labelled deny=true is refused and the others pass,
# labelled by the mutating webhook
(cd "$here/.." && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$work/webhook" ./test/webhook) || dump "build the test webhook"
on 2 'mkdir -p /opt/webhook' || dump "node-2's webhook directory"
docker cp "$work/webhook" "$(node 2):/opt/webhook/webhook" >/dev/null || dump "the webhook onto node-2"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=admit-ca -addext basicConstraints=critical,CA:TRUE \
	-addext keyUsage=keyCertSign -keyout "$work/admit-ca.key" -out "$work/admit-ca.crt" 2>/dev/null || dump "the webhook's CA"
openssl req -newkey rsa:2048 -nodes -subj /CN=admit -keyout "$work/admit.key" -out "$work/admit.csr" 2>/dev/null || dump "the webhook's key"
printf 'subjectAltName=DNS:admit.default.svc\nextendedKeyUsage=serverAuth\n' >"$work/admit.ext"
openssl x509 -req -in "$work/admit.csr" -CA "$work/admit-ca.crt" -CAkey "$work/admit-ca.key" -CAcreateserial -days 1 \
	-extfile "$work/admit.ext" -out "$work/admit.crt" 2>/dev/null || dump "the webhook's certificate"
k create secret tls admit-tls --cert "$work/admit.crt" --key "$work/admit.key" >/dev/null || dump "the webhook's secret"
cat <<'YAML' | k apply -f - >/dev/null || dump "the webhook's pod and service"
apiVersion: v1
kind: Pod
metadata: {name: admit, labels: {app: admit}}
spec:
  nodeName: node-2
  terminationGracePeriodSeconds: 1
  containers:
  - name: webhook
    image: mirror.gcr.io/library/busybox:1.37
    command: [/opt/webhook/webhook, --listen, ':8443', --cert, /tls/tls.crt, --key, /tls/tls.key]
    volumeMounts:
    - {name: bin, mountPath: /opt/webhook, readOnly: true}
    - {name: tls, mountPath: /tls, readOnly: true}
  volumes:
  - {name: bin, hostPath: {path: /opt/webhook, type: Directory}}
  - {name: tls, secret: {secretName: admit-tls}}
---
apiVersion: v1
kind: Service
metadata: {name: admit}
spec:
  selector: {app: admit}
  ports: [{name: https, port: 443, targetPort: 8443}]
---
apiVersion: v1
kind: Namespace
metadata: {name: admit-test}
YAML
k wait --for=condition=Ready pod/admit --timeout=120s >/dev/null || dump "the webhook's pod"
until_ok 60 "the webhook's endpoint" "kubectl --kubeconfig $kc get endpointslices -l kubernetes.io/service-name=admit -o jsonpath='{.items[*].endpoints[*].addresses[*]}' | grep -q ."
ca=$(base64 <"$work/admit-ca.crt" | tr -d '\n')
for kind in Validating Mutating; do
	path=/validate
	[ $kind = Validating ] || path=/mutate
	cat <<YAML | k apply -f - >/dev/null || dump "the ${kind}WebhookConfiguration"
apiVersion: admissionregistration.k8s.io/v1
kind: ${kind}WebhookConfiguration
metadata: {name: admit}
webhooks:
- name: admit.webhook.example.com
  clientConfig:
    service: {namespace: default, name: admit, path: $path}
    caBundle: $ca
  rules: [{operations: [CREATE], apiGroups: [""], apiVersions: [v1], resources: [configmaps]}]
  namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: admit-test}}
  sideEffects: None
  admissionReviewVersions: [v1]
  timeoutSeconds: 5
YAML
done
printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: refused, namespace: admit-test, labels: {deny: "true"}}\n' >"$work/refused.yaml"
for n in 1 2 3; do
	kcn=$kc
	if [ "$n" != 1 ]; then
		kcn=$work/kubeconfig-$n
		[ -s "$kcn" ] || on "$n" 'sax k kubeconfig' >"$kcn" || dump "node-$n's kubeconfig"
	fi
	# each server's webhook cache follows the store: the first refusal may lag
	until_ok 60 "a refusal through node-$n's server" \
		"kubectl --kubeconfig $kcn apply --dry-run=server -f $work/refused.yaml 2>&1 | grep -q 'denied the request'"
	kubectl --kubeconfig "$kcn" apply -f "$work/refused.yaml" 2>&1 | grep -q 'refused by the test webhook' ||
		dump "a ConfigMap labelled deny=true, through node-$n's server"
	kubectl --kubeconfig "$kcn" -n admit-test create configmap "allowed-$n" --from-literal=a=1 >/dev/null ||
		dump "an allowed ConfigMap, through node-$n's server"
	[ "$(k -n admit-test get cm "allowed-$n" -o jsonpath='{.metadata.labels.admitted}')" = yes ] ||
		dump "the mutating webhook's label, through node-$n's server"
done
k -n admit-test get cm refused >/dev/null 2>&1 && dump "the refused ConfigMap was stored"
# the configurations go first, so no later step meets them
k delete validatingwebhookconfiguration admit >/dev/null || dump "delete the ValidatingWebhookConfiguration"
k delete mutatingwebhookconfiguration admit >/dev/null || dump "delete the MutatingWebhookConfiguration"
k delete ns admit-test --wait=false >/dev/null
k delete pod admit --grace-period=1 >/dev/null
k delete service admit >/dev/null
k delete secret admit-tls >/dev/null
say "admission webhooks behind a Service, called by every server at the pod's IP"
