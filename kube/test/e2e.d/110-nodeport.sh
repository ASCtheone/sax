# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 11. a node port on every node's address
k expose deploy/web --name web-np --type NodePort --port 80 --target-port 8080 >/dev/null
np=$(k get svc web-np -o jsonpath='{.spec.ports[0].nodePort}')
for n in $nodes; do
	until_ok 30 "node port $np on node-$n" "curl -fsS -m 2 http://$(ip_of "$n"):$np/"
done
say "node port $np answers on all 3 nodes"
