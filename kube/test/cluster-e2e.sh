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
# saxvm pods too; needs /dev/kvm). Needs docker, kubectl, go and openssl on the host,
# and the host's kernel's WireGuard and br_netfilter (loaded here). KEEP=1
# keeps the machines afterwards (docker exec -it saxk-node-1 bash); ARCH=arm64
# takes arm64 .debs instead.
#
# The steps are e2e.d/*.sh, run in order in this shell (a step may count
# on what the ones before it did); STEPS='030-* 2*' runs only those
# (with cluster-up.sh's setup first).
set -eu

here=$(cd "$(dirname "$0")" && pwd)
. "$here/cluster-up.sh"

steps=
for f in "$here"/e2e.d/*.sh; do
	b=$(basename "$f")
	set -f # STEPS' patterns are matched against the names, not expanded
	for p in ${STEPS:-*}; do
		case $b in $p)
			steps="$steps $f"
			break
			;;
		esac
	done
	set +f
done
[ -n "$steps" ] || dump "no step matches STEPS=${STEPS:-*}"
for f in $steps; do
	. "$f"
done

say "ok: the 3-node demo passes (and a 4th node behind NAT)"
