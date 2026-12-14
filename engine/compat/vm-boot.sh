#!/bin/bash
# Times a container's start to exit, runc against the VM runtime, on a
# sax engine (roadmap 7.1's target: a VM boot under 300 ms):
#   DOCKER_HOST=unix:///run/sax/engine.sock engine/compat/vm-boot.sh [RUNS]
set -euo pipefail
: "${DOCKER_HOST:?DOCKER_HOST must name the sax engine}"
runs=${1:-7}
ms() { echo $(( ($2 - $1) / 1000000 )); }
# time_start NAME RUN-ARGS...: best and median start-to-exit over $runs
time_start() {
	local name=$1 t0 t1 all=()
	shift
	docker rm -f "$name" >/dev/null 2>&1 || true
	docker create --name "$name" "$@" alpine:3.22 true >/dev/null
	docker start -a "$name" >/dev/null # warm: image unpacked, caches hot
	for _ in $(seq "$runs"); do
		t0=$(date +%s%N)
		docker start -a "$name" >/dev/null
		t1=$(date +%s%N)
		all+=("$(ms "$t0" "$t1")")
	done
	docker rm -f "$name" >/dev/null
	local sorted
	sorted=$(printf '%s\n' "${all[@]}" | sort -n)
	echo "$name: best $(head -1 <<<"$sorted") ms, median $(sed -n "$(( (runs + 1) / 2 ))p" <<<"$sorted") ms (${all[*]})"
}
docker pull -q alpine:3.22 >/dev/null
time_start boot-runc
time_start boot-vm --isolation vm
# what ran: the hypervisor process while a VM container lives
docker run -d --name boot-probe --isolation vm alpine:3.22 sleep 30 >/dev/null
ps -eo comm,rss --sort=-rss | grep -iE 'qemu|cloud-hyp|containerd-shim|dragonball|virtiofsd' | head -5 || true
docker rm -f boot-probe >/dev/null
