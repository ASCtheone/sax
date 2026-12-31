# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 18. a node behind NAT (as a Mac's sax machine is): node-4 takes no new
# connections from the others (a stateful firewall: they can only answer
# what it starts), joins --behind-nat, and is Ready; its pods reach the
# others' and theirs it through the tunnel it opens, and logs and exec
# reach its agent through it too
n=4
docker run -d --name "$(node $n)" --hostname "node-$n" --network "$net" --ip "$(ip_of $n)" \
	--privileged --cgroupns=private --tmpfs /run --tmpfs /tmp \
	--mount type=volume,dst=/var/lib/containerd --mount type=volume,dst=/var/lib/sax \
	"$image" >/dev/null
nodes="$nodes 4"
until_ok 60 "node-4's systemd" "docker exec $(node 4) sh -c 'systemctl is-system-running 2>/dev/null | grep -Eq \"running|degraded\"'"
for d in $debs; do docker cp "$(ls "$dist"/"${d}"_*_"$arch".deb)" "$(node 4):/root/$d.deb"; done
on 4 "apt-get install -y $(for d in $debs; do printf '/root/%s.deb ' "$d"; done) >/dev/null"
until_ok 60 "node-4's engine" "docker exec $(node 4) test -S /run/sax/engine.sock"
on 4 'iptables -I INPUT -i eth0 -m conntrack --ctstate NEW -j DROP' || dump "node-4's firewall"
! on 1 "curl -sk --max-time 3 https://$(ip_of 4):10250/healthz" >/dev/null 2>&1 || dump "node-4 is reachable: no firewall"
join4=$(on 1 'sax k token create') || dump "a token for node-4"
on 4 "$join4 --node-ip $(ip_of 4) --behind-nat" || dump "join node-4 behind NAT"
until_ok 120 "node-4 Ready" "kubectl --kubeconfig $kc get node node-4 --no-headers | grep -q ' Ready '"
[ "$(k get node node-4 -o jsonpath='{.metadata.annotations.k\.sax\.dev/behind-nat}')" = true ] || dump "node-4 not marked behind NAT"
until_ok 60 "node-4's address is its tunnel's" "kubectl --kubeconfig $kc get node node-4 -o jsonpath='{.status.addresses[?(@.type==\"InternalIP\")].address}' | grep -q '^10\.244\.'"
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: natweb}
spec:
  nodeName: node-4
  terminationGracePeriodSeconds: 1
  containers:
  - name: c
    image: mirror.gcr.io/library/busybox:1.36
    command: [sh, -c, 'mkdir -p /www && echo behind-nat > /www/index.html && echo serving && exec httpd -f -p 8080 -h /www']
---
apiVersion: v1
kind: Pod
metadata: {name: natclient}
spec:
  nodeName: node-1
  terminationGracePeriodSeconds: 1
  containers:
  - name: c
    image: mirror.gcr.io/library/busybox:1.36
    command: [sleep, '3600']
YAML
until_ok 120 "natweb and natclient run" "[ \"\$(kubectl --kubeconfig $kc get pod natweb natclient -o jsonpath='{.items[*].status.phase}')\" = 'Running Running' ]"
until_ok 60 "logs from node-4" "kubectl --kubeconfig $kc logs natweb | grep -q serving"
[ "$(k exec natweb -- cat /www/index.html)" = behind-nat ] || dump "exec on node-4"
webip=$(k get pod natweb -o jsonpath='{.status.podIP}')
until_ok 60 "node-1's pod reaches node-4's" "[ \"\$(kubectl --kubeconfig $kc exec natclient -- wget -qO- -T 3 http://$webip:8080/)\" = behind-nat ]"
k delete pod natweb natclient --wait=false >/dev/null
say "a node behind NAT: Ready, logs and exec, pods reach each other"
