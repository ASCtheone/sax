#!/bin/bash
# Checks for --isolation vm (roadmap 7.1): containers in their own VM
# through the engine's VM runtime (Kata Containers), against a sax engine
# that found containerd-shim-kata-v2:
#   DOCKER_HOST=unix:///run/sax/engine.sock engine/compat/vm-suite.sh
# Needs KVM, curl, and the docker CLI.
set -euo pipefail
: "${DOCKER_HOST:?DOCKER_HOST must name the sax engine}"
fail() { echo "line ${BASH_LINENO[0]}: $*" >&2; exit 1; }
cleanup() { docker rm -f sax-vm-web >/dev/null 2>&1 || true; rm -rf "$work"; }
work=$(mktemp -d)
trap cleanup EXIT

docker info --format '{{json .Runtimes}}' | grep -q '"kata"' || fail "kata not in /info's runtimes"
host=$(uname -r)
guest=$(docker run --rm --isolation vm alpine:3.22 uname -r)
echo "host kernel $host, container kernel $guest"
[ "$guest" != "$host" ] || fail "--isolation vm ran on the host kernel"
[ "$(docker run --rm --runtime kata alpine:3.22 uname -r)" = "$guest" ] || fail "--runtime kata"
[ "$(docker run --rm alpine:3.22 uname -r)" = "$host" ] || fail "the default runtime is not runc"
docker run -d --name sax-vm-web --isolation vm alpine:3.22 sleep 300 >/dev/null
[ "$(docker inspect -f '{{.HostConfig.Runtime}} {{.HostConfig.Isolation}}' sax-vm-web)" = "kata vm" ] || fail "inspect"
[ "$(docker exec sax-vm-web uname -r)" = "$guest" ] || fail "exec in the VM"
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

# what a VM can't share is refused
! docker run --rm --isolation vm --network host alpine:3.22 true 2>/dev/null || fail "network host accepted"
! docker run --rm --isolation vm --privileged alpine:3.22 true 2>/dev/null || fail "privileged accepted"
! docker run --rm --isolation hyperv alpine:3.22 true 2>/dev/null || fail "hyperv accepted"
echo "vm suite passed"
