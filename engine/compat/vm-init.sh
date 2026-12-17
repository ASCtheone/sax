#!/bin/bash
# Checks saxvm's init mode (VM images, phase 1): a container whose command
# is systemd boots it as PID 1 of its own namespaces, in its own VM. Its
# enabled services start, docker exec sees what systemd sees, docker stop
# halts it cleanly (not a kill at the timeout), and what it wrote is still
# there after a start. Against a sax engine whose VM runtime is saxvm:
#   DOCKER_HOST=unix:///run/sax/engine.sock engine/compat/vm-init.sh
set -euo pipefail
: "${DOCKER_HOST:?DOCKER_HOST must name the sax engine}"
fail() {
	echo "line ${BASH_LINENO[0]}: $*" >&2
	{
		echo "--- systemd's console (docker logs)"
		docker logs --tail 60 sax-vm-init 2>&1
		echo "--- processes"
		docker exec sax-vm-init ps -ef 2>&1 || docker exec sax-vm-init sh -c 'for p in /proc/[0-9]*; do echo "${p#/proc/} $(tr "\0" " " <$p/cmdline)"; done' 2>&1
		echo "--- failed units"
		docker exec sax-vm-init systemctl --failed --no-pager 2>&1
	} | head -120 >&2 || true
	exit 1
}
img=sax-vm-init:test
cleanup() {
	docker rm -f sax-vm-init sax-vm-init-build >/dev/null 2>&1 || true
	docker rmi "$img" >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup

# a Debian image with systemd and one enabled service, by commit (the
# engine's builder isn't needed); its command is systemd's path, so the
# VM runs in init mode with no annotation
probe='[Unit]
Description=sax probe
[Service]
ExecStart=/bin/sh -c "echo up > /run/sax-probe; exec sleep infinity"
[Install]
WantedBy=multi-user.target'
docker run --name sax-vm-init-build debian:12-slim sh -c "
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -qq && apt-get install -y -qq --no-install-recommends systemd dbus >/dev/null
	printf '%s\n' '$probe' > /etc/systemd/system/sax-probe.service
	systemctl enable sax-probe" >/dev/null
docker commit -c 'CMD ["/lib/systemd/systemd"]' sax-vm-init-build "$img" >/dev/null
docker rm sax-vm-init-build >/dev/null

# running: systemd's own verdict, "degraded" if a unit failed
booted() {
	local state i
	# systemctl fails at once while systemd's socket isn't there yet
	for i in $(seq 120); do
		docker exec sax-vm-init test -S /run/systemd/private 2>/dev/null && break
		sleep 0.5
	done
	state=$(docker exec sax-vm-init timeout 90 systemctl is-system-running --wait 2>&1 || true)
	case $state in
	running) ;;
	degraded) echo "systemd is degraded:"; docker exec sax-vm-init systemctl --failed --no-legend --no-pager ;;
	*) fail "systemd did not boot: $state" ;;
	esac
}

t0=$(date +%s%N)
docker run -d --name sax-vm-init --isolation vm "$img" >/dev/null
booted
echo "systemd in a VM: up in $(( ($(date +%s%N) - t0) / 1000000 )) ms"
[ "$(docker exec sax-vm-init cat /proc/1/comm)" = systemd ] || fail "systemd is not PID 1"
[ "$(docker exec sax-vm-init systemd-detect-virt --container)" != none ] || fail "systemd doesn't know it's in a container"
[ "$(docker exec sax-vm-init systemctl is-active sax-probe)" = active ] || fail "an enabled service didn't start"
[ "$(docker exec sax-vm-init cat /run/sax-probe)" = up ] || fail "the service's /run isn't the exec's"
docker exec sax-vm-init systemd-run --wait --quiet true || fail "systemd-run from an exec"
docker exec sax-vm-init sh -c 'echo kept > /var/sax-kept'

# docker stop sends SIGTERM: the agent makes it systemd's halt
t0=$(date +%s)
docker stop -t 60 sax-vm-init >/dev/null
took=$(( $(date +%s) - t0 ))
[ "$took" -lt 50 ] || fail "docker stop took ${took}s: systemd was killed, not halted"
echo "systemd in a VM: halted in ${took}s"

docker start sax-vm-init >/dev/null
booted
[ "$(docker exec sax-vm-init cat /var/sax-kept)" = kept ] || fail "a file didn't survive stop and start"
[ "$(docker exec sax-vm-init systemctl is-active sax-probe)" = active ] || fail "the service didn't start again"

# a plain command isn't run in init mode: it shares the agent's PID space
[ "$(docker run --rm --isolation vm alpine:3.22 sh -c 'echo $$')" != 1 ] || fail "a plain container ran in init mode"
echo "vm init suite passed"
