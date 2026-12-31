# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 12. an Ingress of the built-in class, served by every node on :80 and
# :443, with its TLS certificate from a secret
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=app.example.com \
	-addext subjectAltName=DNS:app.example.com -keyout "$work/tls.key" -out "$work/tls.crt" 2>/dev/null
k create secret tls app-tls --cert "$work/tls.crt" --key "$work/tls.key" >/dev/null
k create ingress web --rule='app.example.com/*=web:80,tls=app-tls' >/dev/null
[ "$(k get ingress web -o jsonpath='{.spec.ingressClassName}')" = sax ] || dump "the ingress has no default class"
until_ok 60 "the ingress's addresses" "[ \"\$(kubectl --kubeconfig $kc get ingress web -o jsonpath='{.status.loadBalancer.ingress[*].ip}')\" = '$(for n in $nodes; do printf '%s ' "$(ip_of "$n")"; done | sed 's/ $//')' ]"
for n in $nodes; do
	until_ok 30 "the ingress on node-$n" "curl -fsS -m 2 -H 'Host: app.example.com' http://$(ip_of "$n")/ | grep -q '^web-'"
	until_ok 30 "the ingress over TLS on node-$n" "curl -fsS -m 2 --cacert $work/tls.crt --resolve app.example.com:443:$(ip_of "$n") https://app.example.com/ | grep -q '^web-'"
done
[ "$(curl -s -o /dev/null -w '%{http_code}' -m 2 -H 'Host: elsewhere.example.com' "http://$(ip_of 1)/")" = 404 ] || dump "a host no rule takes"
k delete ingress web >/dev/null
k delete secret app-tls >/dev/null
say "an ingress on every node, over HTTP and HTTPS"
