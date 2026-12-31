#!/bin/sh
# The 3-node demo of docs/plan/sax-k.md (milestone 1's "done when"), on
# three machines that boot with systemd in privileged containers, each
# with sax's packages installed on its own containerd: sax k init on
# node-1, sax k join --control-plane on node-2 and node-3 (node-3 with
# wireguard-go): three servers on Raft. Then workloads, Services, DNS,
# logs, exec, scaling, a rolling update, node ports, losing node-1's
# server, losing node-2, and a backup restored.
#   kube/test/cluster-e2e.sh DIST
# DIST has the amd64 sax, sax-cm and sax-k .debs (and sax-vm's, for VM=1:
# saxvm pods too; needs /dev/kvm). Needs docker and kubectl on the host,
# and the host's kernel's WireGuard and br_netfilter (loaded here). KEEP=1
# keeps the machines afterwards (docker exec -it saxk-node-1 bash).
set -eu

dist=${1:?usage: cluster-e2e.sh DIST}
dist=$(cd "$dist" && pwd)
net=saxk-e2e
subnet=172.31.250
image=saxk-e2e-node:ubuntu
nodes="1 2 3"
work=$(mktemp -d)
kc=$work/kubeconfig

say() { printf '== cluster-e2e: %s\n' "$*"; }
node() { echo "saxk-node-$1"; }
ip_of() { echo "$subnet.1$1"; }
on() { n=$1; shift; docker exec "$(node "$n")" sh -c "$*"; }
k() { kubectl --kubeconfig "$kc" "$@"; }
sk() { on 1 "sax k $*"; } # the same through sax k, on node-1

dump() {
	say "FAILED: $*"
	k get nodes -o wide 2>&1 || true
	k get pods -A -o wide 2>&1 || true
	k get endpointslices -A 2>&1 || true
	for n in $nodes; do
		echo "---- $(node "$n")"
		on "$n" 'journalctl -u sax-k-server -u sax-k-agent -n 60 --no-pager' 2>&1 || true
	done
	exit 1
}

# until TIMEOUT WHAT CHECK: waits until the shell command CHECK succeeds
until_ok() {
	t=$1 what=$2 check=$3 i=0
	until sh -c "$check" >/dev/null 2>&1; do
		i=$((i + 1))
		[ $i -lt "$t" ] || dump "$what (after ${t}s)"
		sleep 1
	done
}

cleanup() {
	if [ "${KEEP:-}" = 1 ]; then
		say "kept the machines: docker exec -it $(node 1) bash"
	else
		for n in $nodes; do docker rm -f -v "$(node "$n")" >/dev/null 2>&1 || true; done
		docker network rm "$net" >/dev/null 2>&1 || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT

sudo modprobe wireguard 2>/dev/null || true
sudo modprobe br_netfilter 2>/dev/null || true

cat >"$work/Dockerfile" <<'EOF'
FROM mirror.gcr.io/library/ubuntu:24.04
RUN apt-get -o Acquire::Retries=5 update && DEBIAN_FRONTEND=noninteractive apt-get -o Acquire::Retries=5 install -y \
  --no-install-recommends systemd systemd-sysv dbus containerd iptables iproute2 kmod curl ca-certificates && apt-get clean
STOPSIGNAL SIGRTMIN+3
CMD ["/usr/lib/systemd/systemd"]
EOF
for try in 1 2 3; do
	docker build -q -t "$image" "$work" >/dev/null && break
	[ $try -lt 3 ] || exit 1
	sleep $((try * 15))
done

docker network rm "$net" >/dev/null 2>&1 || true
docker network create --subnet "$subnet.0/24" "$net" >/dev/null
debs="sax sax-cm sax-k"
[ -z "${VM:-}" ] || debs="$debs sax-vm"
for n in $nodes; do
	docker rm -f -v "$(node "$n")" >/dev/null 2>&1 || true
	# containerd needs a real filesystem: its state in anonymous volumes
	docker run -d --name "$(node "$n")" --hostname "node-$n" --network "$net" --ip "$(ip_of "$n")" \
		--privileged --cgroupns=private --tmpfs /run --tmpfs /tmp \
		--mount type=volume,dst=/var/lib/containerd --mount type=volume,dst=/var/lib/sax \
		"$image" >/dev/null
done
for n in $nodes; do
	until_ok 60 "node-$n's systemd" "docker exec $(node "$n") sh -c 'systemctl is-system-running 2>/dev/null | grep -Eq \"running|degraded\"'"
	for d in $debs; do docker cp "$(ls "$dist"/"${d}"_*_amd64.deb)" "$(node "$n"):/root/$d.deb"; done
	on "$n" "apt-get install -y $(for d in $debs; do printf '/root/%s.deb ' "$d"; done) >/dev/null"
	until_ok 60 "node-$n's engine" "docker exec $(node "$n") test -S /run/sax/engine.sock"
done
say "3 machines with sax installed"

# 1. init on node-1: short grace periods, for steps 13 and 14 (every
# server gets them: any may run the controllers)
grace='--node-grace-period=20s --default-toleration-seconds=20'
on 1 "sax k init --node-ip $(ip_of 1) --server-args '$grace'" >"$work/init" ||
	dump "sax k init"
cat "$work/init" | sed -E 's/--token [a-z0-9.]+/--token <token>/'
grep -q 'sudo sax k join ' "$work/init" || dump "init printed no join command"
on 1 'systemctl is-active sax-k-server sax-k-agent' >/dev/null || dump "init's units"
join=$(on 1 'sax k token create --control-plane') || dump "a control-plane token"
case "$join" in *" --control-plane") ;; *) dump "token create --control-plane printed $join" ;; esac

# 2. node-2 and node-3 join the control plane (node-3 on wireguard-go):
# three servers, each a node too
on 2 "$join --node-ip $(ip_of 2) --server-args '$grace'" || dump "join node-2"
on 3 "$join --node-ip $(ip_of 3) --server-args '$grace' --agent-args --wireguard=userspace" || dump "join node-3"
on 1 'sax k kubeconfig' >"$kc"
until_ok 120 "3 Ready nodes" "[ \$(kubectl --kubeconfig $kc get nodes --no-headers | grep -c ' Ready ') = 3 ]"
on 1 'sax k status'
on 1 'sax k members' | tee "$work/members"
[ "$(grep -c ' https://' "$work/members")" = 3 ] && [ "$(grep -c ' leader ' "$work/members")" = 1 ] || dump "3 servers, one leading"
# (the tunnel comes up once node-3 has its pods' CIDR, which may be after
# it is Ready)
until_ok 60 "node-3 on wireguard-go" "docker exec $(node 3) sh -c 'journalctl -u sax-k-agent --no-pager | grep -q \"using wireguard-go\"'"
say "3 servers on Raft, 3 nodes Ready (node-3 on wireguard-go)"

# 3. the workload, applied with sax k
cat >"$work/web.yaml" <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  replicas: 4
  selector: {matchLabels: {app: web, variant: ctr}}
  template:
    metadata: {labels: {app: web, variant: ctr}}
    spec:
      containers:
      - name: web
        image: mirror.gcr.io/library/busybox:1.37
        command: [sh, -c, 'mkdir -p /www && hostname > /www/index.html && echo started && exec httpd -f -p 8080 -h /www']
        ports: [{containerPort: 8080}]
---
apiVersion: v1
kind: Service
metadata: {name: web}
spec:
  selector: {app: web}
  ports: [{port: 80, targetPort: 8080}]
EOF
if [ -n "${VM:-}" ]; then
	cat >>"$work/web.yaml" <<'EOF'
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web-vm}
spec:
  replicas: 2
  selector: {matchLabels: {app: web, variant: vm}}
  template:
    metadata: {labels: {app: web, variant: vm}}
    spec:
      runtimeClassName: saxvm
      containers:
      - name: web
        image: mirror.gcr.io/library/busybox:1.37
        command: [sh, -c, 'mkdir -p /www && hostname > /www/index.html && exec httpd -f -p 8080 -h /www']
EOF
fi
docker cp "$work/web.yaml" "$(node 1):/root/web.yaml"
sk apply -f /root/web.yaml || dump "sax k apply"
k rollout status deploy/web --timeout=240s || dump "web's rollout"
[ -z "${VM:-}" ] || k rollout status deploy/web-vm --timeout=300s || dump "web-vm's rollout"
spread=$(k get pods -l variant=ctr -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u | wc -l)
[ "$spread" = 3 ] || dump "web's 4 pods are on $spread nodes, not 3"
say "web spread over the 3 nodes"

# 4. from a pod on node-1, the service by name reaches pods on every node
k run client --image=mirror.gcr.io/library/busybox:1.37 --overrides='{"spec":{"nodeName":"node-1"}}' -- sleep 3600 >/dev/null
k wait --for=condition=Ready pod/client --timeout=120s >/dev/null || dump "the client pod"
k exec client -- sh -c 'for i in $(seq 60); do wget -q -T 2 -O - http://web.default.svc.cluster.local/; done' >"$work/answers" ||
	dump "the service from a pod"
for n in $nodes; do
	hit=0
	for p in $(k get pods -l variant=ctr --field-selector "spec.nodeName=node-$n" -o name | sed 's#pod/##'); do
		grep -qx "$p" "$work/answers" && hit=1
	done
	[ $hit = 1 ] || dump "no answer from node-$n's pods: $(sort "$work/answers" | uniq -c | tr '\n' ' ')"
done
say "web.default.svc.cluster.local reaches pods on all 3 nodes"

# 5. logs (and following them), exec, scale, a rolling update
pod=$(k get pods -l variant=ctr --field-selector spec.nodeName=node-3 -o name | head -1)
sk logs "$pod" | grep -qx started || dump "sax k logs"
(timeout 5 kubectl --kubeconfig "$kc" logs -f "$pod" || true) | grep -qx started || dump "kubectl logs -f"
[ "$(sk exec "$pod" -- hostname)" = "${pod#pod/}" ] || dump "sax k exec"
[ "$(echo hostname | k exec -i "$pod" -- sh)" = "${pod#pod/}" ] || dump "kubectl exec -i"
k scale deploy/web --replicas 6 >/dev/null
k rollout status deploy/web --timeout=180s >/dev/null || dump "scale to 6"
k set image deploy/web web=mirror.gcr.io/library/busybox:1.36 >/dev/null
k rollout status deploy/web --timeout=300s || dump "the rolling update"
# the old pods go once their grace period ends (httpd ignores SIGTERM)
until_ok 90 "pods left on the old image" "[ \"\$(kubectl --kubeconfig $kc get pods -l variant=ctr --no-headers -o custom-columns=I:.spec.containers[0].image | sort -u)\" = mirror.gcr.io/library/busybox:1.36 ]"
say "logs, exec, scale and a rolling update"

# 6. port-forward to a pod on node-3 from this machine, and attach to a
# container's own stdin and stdout
pod=$(k get pods -l variant=ctr --field-selector spec.nodeName=node-3 -o name | head -1) # one after the update
k port-forward "$pod" 18080:8080 >"$work/pf" 2>&1 &
pf=$!
until_ok 30 "the port-forward" "curl -fsS -m 2 http://127.0.0.1:18080/ | grep -qx '${pod#pod/}'"
kill "$pf" 2>/dev/null; wait "$pf" 2>/dev/null || true
echo hello | k run attach-me -i --rm --restart=Never --image=mirror.gcr.io/library/busybox:1.36 --overrides='{"spec":{"nodeName":"node-2"}}' \
	-- sh -c 'read x; echo got $x' >"$work/attach.out" 2>"$work/attach.err" || true
if [ "$(grep -v '^pod ' "$work/attach.out")" != "got hello" ]; then
	echo "--- kubectl run -i: stdout"; cat "$work/attach.out"; echo "--- stderr"; cat "$work/attach.err"
	dump "kubectl run -i (attach)"
fi
say "port-forward and attach"

# 6a. VM=1: a micro-VM pod of two containers in one VM (k5.7)
[ -z "${VM:-}" ] || . "$(dirname "$0")/e2e-vm-pods.sh"

# 7. a DaemonSet runs a pod on every node and rolls a new image out
# node by node; rollout history and undo work on it
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: node-agent}
spec:
  selector: {matchLabels: {app: node-agent}}
  template:
    metadata: {labels: {app: node-agent}}
    spec:
      terminationGracePeriodSeconds: 2
      containers:
      - {name: c, image: mirror.gcr.io/library/busybox:1.36, command: [sleep, '3600']}
YAML
k rollout status ds/node-agent --timeout=180s >/dev/null || dump "the daemonset"
[ "$(k get pods -l app=node-agent --no-headers -o custom-columns=N:.spec.nodeName | sort | tr '\n' ' ')" = "node-1 node-2 node-3 " ] || dump "a daemon pod per node"
k set image ds/node-agent c=mirror.gcr.io/library/busybox:1.37 >/dev/null
k rollout status ds/node-agent --timeout=240s >/dev/null || dump "the daemonset's rollout"
k rollout history ds/node-agent | grep -q '^2 ' || dump "daemonset history"
k rollout undo ds/node-agent >/dev/null
k rollout status ds/node-agent --timeout=240s >/dev/null || dump "the daemonset's undo"
until_ok 60 "daemon pods back on busybox:1.36" "[ \"\$(kubectl --kubeconfig $kc get pods -l app=node-agent --no-headers -o custom-columns=I:.spec.containers[0].image | sort -u)\" = mirror.gcr.io/library/busybox:1.36 ]"
k delete ds node-agent >/dev/null
say "a daemonset on every node, rolled out and back"

# 8. a StatefulSet: pods db-0..2 started in order, each with its own
# name in DNS under a headless service; scaled down from the top
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: v1
kind: Service
metadata: {name: db}
spec:
  clusterIP: None
  selector: {app: db}
  ports: [{port: 8080}]
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db}
spec:
  serviceName: db
  replicas: 3
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec:
      terminationGracePeriodSeconds: 2
      containers:
      - name: c
        image: mirror.gcr.io/library/busybox:1.36
        command: [sh, -c, 'mkdir -p /www && hostname > /www/index.html && exec httpd -f -p 8080 -h /www']
YAML
k rollout status sts/db --timeout=240s >/dev/null || dump "the statefulset"
for i in 0 1 2; do
	until_ok 60 "db-$i by name" "[ \"\$(kubectl --kubeconfig $kc exec client -- wget -q -T 2 -O - http://db-$i.db.default.svc.cluster.local:8080/)\" = db-$i ]"
done
k scale sts/db --replicas=1 >/dev/null
until_ok 120 "db scaled down to db-0" "[ \"\$(kubectl --kubeconfig $kc get pods -l app=db --no-headers -o custom-columns=N:.metadata.name | tr '\n' ' ')\" = 'db-0 ' ]"
k delete sts/db svc/db >/dev/null
say "a statefulset: ordered pods with stable names"

# 9. a persistent volume: a StatefulSet's claim, provisioned by the
# default local-path class on the node its pod went to, keeps its data
# when the pod is replaced, is backed up and restored with sax k volume;
# deleted with the claim, its directory goes
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: vol}
spec:
  serviceName: vol
  replicas: 1
  selector: {matchLabels: {app: vol}}
  template:
    metadata: {labels: {app: vol}}
    spec:
      terminationGracePeriodSeconds: 1
      containers:
      - name: c
        image: mirror.gcr.io/library/busybox:1.36
        command: [sh, -c, '[ -s /data/stamp ] || cat /proc/sys/kernel/random/uuid > /data/stamp; exec sleep 3600']
        volumeMounts: [{name: data, mountPath: /data}]
  volumeClaimTemplates:
  - metadata: {name: data}
    spec:
      accessModes: [ReadWriteOnce]
      resources: {requests: {storage: 64Mi}}
YAML
k rollout status sts/vol --timeout=180s >/dev/null || dump "the statefulset with a volume"
[ "$(k get pvc data-vol-0 -o jsonpath='{.status.phase} {.spec.storageClassName}')" = "Bound local-path" ] || dump "the claim data-vol-0"
pv=$(k get pvc data-vol-0 -o jsonpath='{.spec.volumeName}')
host=$(k get pod vol-0 -o jsonpath='{.spec.nodeName}')
[ "$(k get pv "$pv" -o jsonpath='{.spec.nodeAffinity.required.nodeSelectorTerms[0].matchExpressions[0].values[0]}')" = "$host" ] ||
	dump "volume $pv isn't on $host"
stamp=$(k exec vol-0 -- cat /data/stamp)
[ -n "$stamp" ] || dump "nothing written to the volume"
k delete pod vol-0 --wait=false >/dev/null
until_ok 120 "vol-0 back with its data" "[ \"\$(kubectl --kubeconfig $kc exec vol-0 -- cat /data/stamp)\" = '$stamp' ]"
# back the volume up (from node-1, whichever node holds it), change it,
# restore it: refused while vol-0 uses it, then the backup's data again
on 1 'sax k volume backup data-vol-0 /root/vol.tar.gz' || dump "volume backup"
k exec vol-0 -- sh -c 'echo changed > /data/stamp' || dump "change the volume"
on 1 'sax k volume restore data-vol-0 /root/vol.tar.gz --replace' 2>&1 | grep -q 'in use by pod default/vol-0' || dump "a restore under a running pod"
k scale sts vol --replicas=0 >/dev/null
until_ok 60 "vol-0 stopped" "! kubectl --kubeconfig $kc get pod vol-0"
on 1 'sax k volume restore data-vol-0 /root/vol.tar.gz --replace' || dump "volume restore"
k scale sts vol --replicas=1 >/dev/null
until_ok 120 "vol-0 back with the backup's data" "[ \"\$(kubectl --kubeconfig $kc exec vol-0 -- cat /data/stamp)\" = '$stamp' ]"
dir=$(k get pv "$pv" -o jsonpath='{.spec.hostPath.path}')
k delete sts/vol >/dev/null
until_ok 60 "vol-0 gone" "! kubectl --kubeconfig $kc get pod vol-0"
k delete pvc data-vol-0 >/dev/null
until_ok 60 "volume $pv reclaimed" "! kubectl --kubeconfig $kc get pv $pv"
on "${host#node-}" "[ ! -e '$dir' ]" || dump "$dir is still on $host"
say "a persistent volume, provisioned, kept across pods, backed up and restored, reclaimed"

# 10. drain node-3 under a disruption budget: its pods are evicted one at
# a time, web keeps its replicas available, then node-3 comes back
k create pdb web --selector=app=web,variant=ctr --max-unavailable=1 >/dev/null
until_ok 60 "web's budget counted" "[ \"\$(kubectl --kubeconfig $kc get pdb web -o jsonpath='{.status.expectedPods}')\" = 6 ]"
k drain node-3 --ignore-daemonsets --delete-emptydir-data --timeout=300s >"$work/drain" 2>&1 || { cat "$work/drain"; dump "drain node-3"; }
k get node node-3 --no-headers | grep -q SchedulingDisabled || dump "node-3 cordoned"
[ -z "$(k get pods -A --field-selector spec.nodeName=node-3 --no-headers -o custom-columns=D:.metadata.deletionTimestamp | grep '<none>')" ] || dump "pods left on node-3"
k rollout status deploy/web --timeout=180s >/dev/null || dump "web after the drain"
k uncordon node-3 >/dev/null
k delete pdb web >/dev/null
say "node-3 drained under a disruption budget and back"

# 11. a node port on every node's address
k expose deploy/web --name web-np --type NodePort --port 80 --target-port 8080 >/dev/null
np=$(k get svc web-np -o jsonpath='{.spec.ports[0].nodePort}')
for n in $nodes; do
	until_ok 30 "node port $np on node-$n" "curl -fsS -m 2 http://$(ip_of "$n"):$np/"
done
say "node port $np answers on all 3 nodes"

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

# 13. lose node-1's server: the other two carry on; every agent (node-1's
# talked to it) goes on through them and stays Ready past the grace
# period; kubectl on node-1 too; the kubernetes service drops it
on 1 'systemctl stop sax-k-server' || dump "stop node-1's server"
kc2="$work/kubeconfig-2"
on 2 'sax k kubeconfig' >"$kc2"
until_ok 60 "node-2's server ready" "kubectl --kubeconfig $kc2 get --raw /readyz"
sleep 30 # past the 20s grace period
[ "$(kubectl --kubeconfig "$kc2" get nodes --no-headers | grep -c ' Ready ')" = 3 ] || dump "nodes not Ready without node-1's server"
on 1 'sax k get nodes' >/dev/null || dump "sax k on node-1 without its server"
until_ok 60 "the kubernetes service without node-1" "[ \"\$(kubectl --kubeconfig $kc2 get endpointslice kubernetes -o jsonpath='{.endpoints[*].addresses[0]}' | wc -w)\" = 2 ]"
kubectl --kubeconfig "$kc2" scale deploy web --replicas=6 >/dev/null || dump "a write without node-1's server"
on 1 'systemctl start sax-k-server' || dump "start node-1's server"
until_ok 60 "node-1's server back" "kubectl --kubeconfig $kc get --raw /readyz"
say "node-1's server lost: the cluster, its agents and kubectl carried on"

# 14. lose node-2 (a server too): NotReady, its pods back on node-1 and
# node-3, the service still answering
docker stop "$(node 2)" >/dev/null
until_ok 90 "node-2 NotReady" "kubectl --kubeconfig $kc get node node-2 --no-headers | grep -q NotReady"
# (pods there stay Terminating: nothing is left to finish them)
until_ok 180 "node-2's pods replaced" "! kubectl --kubeconfig $kc get pods -l variant=ctr --field-selector spec.nodeName=node-2 --no-headers -o custom-columns=D:.metadata.deletionTimestamp | grep -q '<none>' && [ \"\$(kubectl --kubeconfig $kc get deploy web -o jsonpath='{.status.availableReplicas}')\" = 6 ]"
k exec client -- sh -c 'for i in $(seq 20); do wget -q -T 2 -O /dev/null http://web/ || exit 1; done' || dump "the service without node-2"
say "node-2 lost: its pods moved, the service kept answering"

# 15. sax k get and delete do what kubectl does
[ "$(sk get deploy web -o jsonpath='{.spec.replicas}')" = 6 ] || dump "sax k get"
sk delete -f /root/web.yaml >/dev/null || dump "sax k delete"
until_ok 120 "web's pods gone" "[ -z \"\$(kubectl --kubeconfig $kc get pods -l app=web -o name --field-selector spec.nodeName!=node-2)\" ]"
# 16. a Job runs to completion, a CronJob starts one on its schedule
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: batch/v1
kind: Job
metadata: {name: count}
spec:
  completions: 3
  parallelism: 2
  completionMode: Indexed
  template:
    spec:
      restartPolicy: Never
      containers:
      - {name: c, image: mirror.gcr.io/library/busybox:1.36, command: [sh, -c, 'echo index $JOB_COMPLETION_INDEX']}
YAML
k wait --for=condition=Complete job/count --timeout=180s >/dev/null || dump "the indexed job"
[ "$(k get job count -o jsonpath='{.status.completedIndexes}')" = 0-2 ] || dump "completed indexes"
k logs -l batch.kubernetes.io/job-completion-index=1 | grep -qx 'index 1' || dump "job logs"
k create cronjob tick --image mirror.gcr.io/library/busybox:1.36 --schedule '* * * * *' -- true >/dev/null
until_ok 150 "tick's first job complete" "kubectl --kubeconfig $kc get jobs --no-headers | grep '^tick-' | grep -q Complete"
k delete cronjob tick >/dev/null
until_ok 60 "tick's jobs collected" "! kubectl --kubeconfig $kc get jobs --no-headers | grep -q '^tick-'"
say "jobs and cronjobs run"

# 17. back the store up while it runs, change something, restore it: the
# change is gone, what came before is there, and the agents carry on.
# node-1 is then a control plane of one; node-3's server, left without a
# quorum, is not ready, and node-3's agent goes on through node-1's
on 1 "sax k backup /root/store.bak" >/dev/null || dump "sax k backup"
k create configmap after-backup --from-literal=a=1 >/dev/null
on 1 "systemctl stop sax-k-server && sax k restore /root/store.bak && systemctl start sax-k-server" >/dev/null || dump "sax k restore"
until_ok 60 "the server back after the restore" "kubectl --kubeconfig $kc get --raw /readyz"
! k get configmap after-backup >/dev/null 2>&1 || dump "a change after the backup survived the restore"
k get job count >/dev/null || dump "what came before the backup"
k run after-restore --image=mirror.gcr.io/library/busybox:1.36 --restart=Never --overrides='{"spec":{"nodeName":"node-1"}}' -- true >/dev/null
until_ok 120 "a pod runs after the restore" "[ \"\$(kubectl --kubeconfig $kc get pod after-restore -o jsonpath='{.status.phase}')\" = Succeeded ]"
[ "$(on 1 'sax k members' | grep -c ' https://')" = 1 ] || dump "a control plane of one after the restore"
sleep 30 # past the 20s grace period
until_ok 60 "node-3 Ready after the restore" "kubectl --kubeconfig $kc get node node-3 --no-headers | grep -q ' Ready '"
say "the store backed up and restored"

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
for d in $debs; do docker cp "$(ls "$dist"/"${d}"_*_amd64.deb)" "$(node 4):/root/$d.deb"; done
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

say "ok: the 3-node demo passes (and a 4th node behind NAT)"
