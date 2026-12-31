#!/bin/sh
# Sourced by cluster-e2e.sh and conformance.sh (with DIST as $1): three
# machines that boot with systemd in privileged containers, each with
# sax's packages installed on its own containerd; sax k init on node-1,
# sax k join --control-plane on node-2 and node-3 (node-3 with
# wireguard-go): three servers on Raft, three Ready nodes, and $kc the
# admin's kubeconfig. Its helpers (say, on, k, sk, until_ok, dump) are
# the steps'. KEEP=1 keeps the machines afterwards.
set -eu

dist=${1:?usage: $0 DIST}
dist=$(cd "$dist" && pwd)
arch=${ARCH:-amd64} # the .debs' (arm64: an arm64 host, e.g. an OrbStack machine)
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
	echo "---- events"
	k get events -A --sort-by=.lastTimestamp 2>&1 | tail -n 40 || true
	# the pods that are not running, as describe tells why
	k get pods -A --no-headers 2>/dev/null | awk '$4 != "Running" && $4 != "Completed" {print $1, $2}' | head -n 5 |
		while read -r ns pod; do
			echo "---- describe $ns/$pod"
			k -n "$ns" get pod "$pod" -o 'jsonpath={range .status.initContainerStatuses[*]}{.name}: {.state}{"\n"}{end}{range .status.containerStatuses[*]}{.name}: {.state}{"\n"}{end}' 2>&1 || true
		done
	for n in $nodes; do
		echo "---- $(node "$n")"
		on "$n" 'journalctl -u sax-k-server -u sax-k-agent -n 60 --no-pager' 2>&1 || true
		echo "---- $(node "$n"): errors"
		on "$n" 'journalctl -u sax-k-agent -u sax-engine --no-pager | grep -i -E "error|fail|refus" | grep -v "Error on socket receive" | tail -n 30' 2>&1 || true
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

# a kept run's machines (and 180-behind-nat's node-4) first: they hold
# the network
for n in $nodes 4; do docker rm -f -v "$(node "$n")" >/dev/null 2>&1 || true; done
docker network rm "$net" >/dev/null 2>&1 || true
docker network create --subnet "$subnet.0/24" "$net" >/dev/null
debs="sax sax-cm sax-k"
[ -z "${VM:-}" ] || debs="$debs sax-vm"
for n in $nodes; do
	# containerd needs a real filesystem: its state in anonymous volumes
	docker run -d --name "$(node "$n")" --hostname "node-$n" --network "$net" --ip "$(ip_of "$n")" \
		--privileged --cgroupns=private --tmpfs /run --tmpfs /tmp \
		--mount type=volume,dst=/var/lib/containerd --mount type=volume,dst=/var/lib/sax \
		"$image" >/dev/null
done
for n in $nodes; do
	until_ok 60 "node-$n's systemd" "docker exec $(node "$n") sh -c 'systemctl is-system-running 2>/dev/null | grep -Eq \"running|degraded\"'"
	for d in $debs; do docker cp "$(ls "$dist"/"${d}"_*_"$arch".deb)" "$(node "$n"):/root/$d.deb"; done
	on "$n" "apt-get install -y $(for d in $debs; do printf '/root/%s.deb ' "$d"; done) >/dev/null"
	until_ok 60 "node-$n's engine" "docker exec $(node "$n") test -S /run/sax/engine.sock"
done
say "3 machines with sax installed"

# 1. init on node-1: short grace periods, for steps 13 and 14 (every
# server gets them: any may run the controllers); GRACE= keeps the
# defaults (upgrade.sh: its restarts are no lost nodes)
grace=${GRACE-'--node-grace-period=20s --default-toleration-seconds=20'}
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
