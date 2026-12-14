#!/bin/bash
# Checks for --isolation vm (roadmap 7.1): containers in their own VM
# through the engine's VM runtime (Kata Containers, or saxvm with
# VM_RUNTIME=saxvm), against a sax engine that found its shim:
#   DOCKER_HOST=unix:///run/sax/engine.sock engine/compat/vm-suite.sh
# GUEST_KERNEL=VERSION also checks the VM boots that kernel (saxvm's own).
# Needs KVM, curl, and the docker CLI.
set -euo pipefail
: "${DOCKER_HOST:?DOCKER_HOST must name the sax engine}"
fail() { echo "line ${BASH_LINENO[0]}: $*" >&2; exit 1; }
cleanup() {
	docker rm -f sax-vm-web sax-vm-a sax-vm-b >/dev/null 2>&1 || true
	docker network rm sax-vm-net sax-vm-sbx >/dev/null 2>&1 || true
	rm -rf "$work"
}
# refused RUN-ARGS... MESSAGE: the run fails with the engine's message
refused() {
	local want=${*: -1} out
	if out=$(docker run --rm "${@:1:$#-1}" 2>&1); then fail "accepted: ${*:1:$#-1}"; fi
	grep -qF "$want" <<<"$out" || fail "${*:1:$#-1}: want \"$want\", got: $out"
}
# the VM runtime under test: saxvm (sax's own) or kata
rt=${VM_RUNTIME:-kata}
# bind mounts: on a Mac, TMPDIR must be in a folder the machine shares
work=$(mktemp -d "${TMPDIR:-/tmp}/sax-vm-suite.XXXXXX")
trap cleanup EXIT

docker info --format '{{json .Runtimes}}' | grep -q "\"$rt\"" || fail "$rt not in /info's runtimes"
# Each kernel boot has its own boot_id: a container in a VM has another
# one than the engine's host (a runc container's). Versions can't tell them
# apart: the Mac machine's kernel and saxvm's guest kernel are both 6.18.
boot='cat /proc/sys/kernel/random/boot_id'
host_boot=$(docker run --rm alpine:3.22 sh -c "$boot")
# with the engine on this host (DOCKER_HOST unset or a unix socket), runc
# shares this kernel; elsewhere (a Mac's machine) a runc container's
# kernel is the engine's: the same boot every time, unlike a VM's
case "${DOCKER_HOST:-unix://}" in
unix://*) local_engine=1 ;;
*) local_engine= ;;
esac
if [ "$(uname -s)" = Linux ] && [ -n "$local_engine" ]; then
	[ "$host_boot" = "$(sh -c "$boot")" ] || fail "the default runtime is not runc"
else
	[ "$host_boot" = "$(docker run --rm alpine:3.22 sh -c "$boot")" ] || fail "the default runtime is not runc (a new kernel each run)"
fi
in_vm() { [ "$1" != "$host_boot" ]; } # in_vm BOOT_ID
guest=$(docker run --rm --isolation vm alpine:3.22 uname -r)
echo "engine host kernel $(docker run --rm alpine:3.22 uname -r), container kernel $guest"
in_vm "$(docker run --rm --isolation vm alpine:3.22 sh -c "$boot")" || fail "--isolation vm ran on the host kernel"
[ -z "${GUEST_KERNEL:-}" ] || [ "$guest" = "$GUEST_KERNEL" ] || fail "guest kernel $guest, want $GUEST_KERNEL"
in_vm "$(docker run --rm --runtime "$rt" alpine:3.22 sh -c "$boot")" || fail "--runtime $rt"
docker run -d --name sax-vm-web --isolation vm alpine:3.22 sleep 300 >/dev/null
[ "$(docker inspect -f '{{.HostConfig.Runtime}} {{.HostConfig.Isolation}}' sax-vm-web)" = "$rt vm" ] || fail "inspect"
in_vm "$(docker exec sax-vm-web sh -c "$boot")" || fail "exec in the VM"
docker rm -f sax-vm-web >/dev/null

# the things a container is used for, through the VM boundary
echo -n shared > "$work/in.txt"
[ "$(docker run --rm --isolation vm -v "$work:/w" alpine:3.22 sh -c 'cat /w/in.txt; echo -n back > /w/out.txt')" = shared ] || fail "bind mount read"
[ "$(cat "$work/out.txt")" = back ] || fail "bind mount write"
[ "$(echo hello | docker run --rm -i --isolation vm alpine:3.22 cat)" = hello ] || fail "stdin"
docker run --rm --isolation vm alpine:3.22 sh -c 'exit 7' && fail "exit code" || [ $? = 7 ] || fail "exit code"
docker run -d --name sax-vm-web --isolation vm -p 18081:80 nginx:alpine >/dev/null
for i in $(seq 60); do curl -fsS -o /dev/null http://127.0.0.1:18081/ && break; sleep 1; done
curl -fsS -o /dev/null http://127.0.0.1:18081/ || fail "published port"
docker run --rm --isolation vm alpine:3.22 wget -q -T 10 -O /dev/null http://example.com || fail "outbound network"
docker logs sax-vm-web 2>&1 | grep -q 'GET / ' || fail "logs"
docker rm -f sax-vm-web >/dev/null
[ "$(docker run --rm --isolation vm --memory 256m alpine:3.22 sh -c 'free -m | awk "/Mem:/ {print \$2}"')" -le 512 ] || fail "--memory sizes the VM"

# what a VM can't share is refused, with the engine's reason
refused --isolation vm --network host alpine:3.22 true "can't use --network host"
hostid=$(docker network inspect -f '{{.Id}}' host)
refused --isolation vm --network "$hostid" alpine:3.22 true "can't use"
refused --isolation vm --privileged alpine:3.22 true "can't use --privileged"
refused --runtime "$rt" --pid host alpine:3.22 true "can't use --pid host"
refused --isolation hyperv alpine:3.22 true "invalid isolation"
refused --runtime nope alpine:3.22 true "unknown or invalid runtime name: nope"

# nothing joins a VM container's namespaces: the machine sees only its VM
docker run -d --name sax-vm-a --isolation vm alpine:3.22 sleep 300 >/dev/null
refused --pid container:sax-vm-a alpine:3.22 ps "its own VM"
refused --network container:sax-vm-a alpine:3.22 true "its own VM"
out=$(docker top sax-vm-a 2>&1) && fail "top: $out"
grep -q "exec ps" <<<"$out" || fail "top: $out"
docker stats --no-stream --format '{{.MemUsage}}' sax-vm-a | grep -q / || fail "stats --no-stream"

# stop, start and restart keep the VM
docker stop -t 1 sax-vm-a >/dev/null
docker start sax-vm-a >/dev/null
in_vm "$(docker exec sax-vm-a sh -c "$boot")" || fail "start after stop"
docker restart -t 1 sax-vm-a >/dev/null
in_vm "$(docker exec sax-vm-a sh -c "$boot")" || fail "restart"
docker rm -f sax-vm-a >/dev/null

# two VM containers on a user network find each other by name
docker network create sax-vm-net >/dev/null
docker run -d --name sax-vm-a --network sax-vm-net --isolation vm nginx:alpine >/dev/null
for i in $(seq 60); do docker run --rm --network sax-vm-net --isolation vm alpine:3.22 wget -q -T 3 -O /dev/null http://sax-vm-a/ 2>/dev/null && break; sleep 1; done
docker run --rm --network sax-vm-net --isolation vm alpine:3.22 wget -q -T 5 -O /dev/null http://sax-vm-a/ || fail "VM to VM by name"
docker rm -f sax-vm-a >/dev/null

# a VM on a sandbox network (sax cm sandbox run --vm): the engine's
# proxy is its only way out, found through the env the engine adds
docker network create --internal -o sax.egress.allow=example.com sax-vm-sbx >/dev/null
docker run --rm --network sax-vm-sbx --isolation vm alpine:3.22 wget -q -T 10 -O /dev/null http://example.com || fail "sandbox VM: allowed host"
docker run --rm --network sax-vm-sbx --isolation vm alpine:3.22 sh -c 'wget -T 10 -O /dev/null http://example.org 2>&1 || true' |
	grep -q '403 Forbidden' || fail "sandbox VM: proxy refuses"
docker run --rm --network sax-vm-sbx --isolation vm alpine:3.22 sh -c 'unset http_proxy HTTP_PROXY; wget -q -T 5 -O /dev/null http://1.1.1.1' &&
	fail "sandbox VM: a way around the proxy"
docker network rm sax-vm-sbx >/dev/null

# saxvm only: pause, live resizing and OOM in the guest
if [ "$rt" = saxvm ]; then
	docker run -d --name sax-vm-a --isolation vm --memory 256m --cpus 1 alpine:3.22 sleep 300 >/dev/null
	docker pause sax-vm-a >/dev/null
	[ "$(docker inspect -f '{{.State.Status}}' sax-vm-a)" = paused ] || fail "pause"
	out=$(docker exec sax-vm-a true 2>&1) && fail "exec in a paused VM: $out"
	docker unpause sax-vm-a >/dev/null
	docker exec sax-vm-a true || fail "exec after unpause"
	[ "$(docker exec sax-vm-a nproc)" = 1 ] || fail "--cpus 1 boots one CPU"
	if [ "$(docker exec sax-vm-a uname -m)" = aarch64 ]; then
		# arm64: no CPU hotplug (no ACPI in the guest), memory only
		out=$(docker update --cpus 2 sax-vm-a 2>&1) && fail "update --cpus 2 accepted on arm64"
		grep -q "keeps the 1 CPUs it booted with" <<<"$out" || fail "update --cpus 2: $out"
		docker update --memory 1g --memory-swap 2g sax-vm-a >/dev/null
	else
		docker update --memory 1g --memory-swap 2g --cpus 2 sax-vm-a >/dev/null
		for i in $(seq 20); do [ "$(docker exec sax-vm-a nproc)" = 2 ] && break; sleep 0.25; done
		[ "$(docker exec sax-vm-a nproc)" = 2 ] || fail "update --cpus 2 hotplugs a CPU"
	fi
	mem=$(docker exec sax-vm-a sh -c 'free -m | awk "/Mem:/ {print \$2}"')
	[ "$mem" -ge 800 ] || fail "update --memory 1g hotplugs memory (have $mem MiB)"
	docker rm -f sax-vm-a >/dev/null
	code=0
	docker run --name sax-vm-b --isolation vm --memory 128m alpine:3.22 tail /dev/zero >/dev/null 2>&1 || code=$?
	[ "$code" = 137 ] || fail "OOM exit code $code"
	[ "$(docker inspect -f '{{.State.OOMKilled}}' sax-vm-b)" = true ] || fail "OOMKilled after an OOM kill in the VM"
	docker rm -f sax-vm-b >/dev/null

	# hardening inside the VM: the seccomp profile, masked and read-only
	# paths, and the container's root as the VM's root
	out=$(docker run --rm --isolation vm alpine:3.22 unshare -U true 2>&1) && fail "default seccomp allowed unshare"
	grep -q "Operation not permitted" <<<"$out" || fail "unshare: $out"
	docker run --rm --isolation vm --security-opt seccomp=unconfined alpine:3.22 unshare -U true || fail "seccomp=unconfined"
	docker run --rm --isolation vm alpine:3.22 sh -c '[ ! -s /proc/kcore ] && ! (echo 1 > /proc/sys/vm/drop_caches) 2>/dev/null && [ ! -e /init ] && [ ! -e /run/sax ]' || fail "masked or read-only paths, or the initramfs, visible"
fi

# start to exit of a VM container (the roadmap's target is a boot under 300 ms)
docker create --name sax-vm-b --isolation vm alpine:3.22 true >/dev/null
best=
for i in 1 2 3; do
	t0=$(date +%s%N); docker start -a sax-vm-b >/dev/null; t1=$(date +%s%N)
	ms=$(( (t1 - t0) / 1000000 ))
	[ -z "$best" ] || [ "$ms" -lt "$best" ] && best=$ms
done
echo "VM container start to exit: best ${best} ms of 3"
docker rm -f sax-vm-b >/dev/null
echo "vm suite passed"
