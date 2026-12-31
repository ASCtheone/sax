# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 12b. NetworkPolicies, across nodes: a server on node-2, clients on
# node-1. A default-deny ingress blocks them (the server's probes, from
# its node, still pass); a policy lets role=client in, by a named port,
# to the pod and through its service, and not the other pod; an egress
# policy blocks the client's traffic except DNS; deleting the policies
# opens everything again
k create namespace netpol >/dev/null
cat <<'YAML' | k -n netpol apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: np-web, labels: {app: np-web}}
spec:
  nodeName: node-2
  terminationGracePeriodSeconds: 1
  containers:
  - name: c
    image: mirror.gcr.io/library/busybox:1.37
    command: [sh, -c, 'mkdir -p /www && echo np-web > /www/index.html && exec httpd -f -p 8080 -h /www']
    ports: [{name: http, containerPort: 8080}]
    readinessProbe: {httpGet: {path: /, port: http}, periodSeconds: 2}
---
apiVersion: v1
kind: Service
metadata: {name: np-web}
spec:
  selector: {app: np-web}
  ports: [{port: 80, targetPort: http}]
---
apiVersion: v1
kind: Pod
metadata: {name: np-client, labels: {role: client}}
spec:
  nodeName: node-1
  terminationGracePeriodSeconds: 1
  containers: [{name: c, image: mirror.gcr.io/library/busybox:1.37, command: [sleep, '3600']}]
---
apiVersion: v1
kind: Pod
metadata: {name: np-other, labels: {role: other}}
spec:
  nodeName: node-1
  terminationGracePeriodSeconds: 1
  containers: [{name: c, image: mirror.gcr.io/library/busybox:1.37, command: [sleep, '3600']}]
YAML
k -n netpol wait --for=condition=Ready pod/np-web pod/np-client pod/np-other --timeout=120s >/dev/null || dump "the netpol pods"
webip=$(k -n netpol get pod np-web -o jsonpath='{.status.podIP}')
svcip=$(k -n netpol get svc np-web -o jsonpath='{.spec.clusterIP}')
# reach POD URL: a check for until_ok (its own shell), and for !
reach() { echo "kubectl --kubeconfig $kc -n netpol exec $1 -- wget -q -T 2 -O - $2"; }
blocked() { echo "! $(reach "$1" "$2")"; }
for p in np-client np-other; do
	until_ok 30 "$p reaches np-web" "$(reach $p "http://$webip:8080/")"
done

cat <<'YAML' | k -n netpol apply -f - >/dev/null
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: default-deny}
spec:
  podSelector: {}
  policyTypes: [Ingress]
YAML
until_ok 30 "the default deny blocks np-client" "$(blocked np-client "http://$webip:8080/")"
sh -c "$(blocked np-other "http://$svcip/")" || dump "np-other reaches np-web's service under a default deny"
sleep 6 # three probe periods
[ "$(k -n netpol get pod np-web -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True ] ||
	dump "np-web's probes, from its node, fail under a default deny"
say "a default-deny ingress blocks pods on another node, not the node's probes"

cat <<'YAML' | k -n netpol apply -f - >/dev/null
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: allow-clients}
spec:
  podSelector: {matchLabels: {app: np-web}}
  ingress:
  - from: [{podSelector: {matchLabels: {role: client}}}]
    ports: [{port: http}]
YAML
until_ok 30 "role=client reaches np-web" "$(reach np-client "http://$webip:8080/")"
until_ok 30 "role=client reaches np-web's service" "$(reach np-client "http://$svcip/")"
sh -c "$(blocked np-other "http://$webip:8080/")" || dump "np-other reaches np-web past the policy"
sh -c "$(blocked np-other "http://$svcip/")" || dump "np-other reaches np-web's service past the policy"
say "a policy lets role=client in (to the pod and its service), not np-other"

cat <<'YAML' | k -n netpol apply -f - >/dev/null
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: client-dns-only}
spec:
  podSelector: {matchLabels: {role: client}}
  policyTypes: [Egress]
  egress:
  - ports: [{protocol: UDP, port: 53}, {protocol: TCP, port: 53}]
YAML
until_ok 30 "the egress policy blocks np-client" "$(blocked np-client "http://$webip:8080/")"
sh -c "$(blocked np-client "http://$svcip/")" || dump "np-client reaches np-web's service past its egress policy"
k -n netpol exec np-client -- nslookup np-web.netpol.svc.cluster.local >/dev/null || dump "np-client's DNS under its egress policy"
say "an egress policy blocks np-client's traffic, not its DNS"

k -n netpol delete networkpolicy --all >/dev/null || dump "delete the policies"
for p in np-client np-other; do
	until_ok 30 "$p reaches np-web without policies" "$(reach $p "http://$webip:8080/")"
done
k delete namespace netpol --wait=false >/dev/null
say "deleting the policies opens np-web again"
