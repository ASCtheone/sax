#!/bin/sh
# Runs the Docker CLI compatibility suite (engine/compat/cli-suite.sh) on a
# Linux distribution, with no VM: the distribution boots with systemd in a
# privileged container, sax is installed on the distribution's own
# containerd, and the suite runs against it. PACKAGE is the tarball
# (installed with install.sh), or the sax (core) .deb or .rpm: the core is
# installed alone and checked, then the sax-term, sax-cm and sax-k packages next
# to it (the package manager).
#   packaging/linux/test-distro.sh ubuntu|fedora|arch PACKAGE
# Needs docker (the host's engine runs the test container). KEEP=1 keeps
# the container afterwards (sax-distro-<name>). ROOTLESS=1 runs the suite
# as a user, on that user's rootless engine (sax-rootless.service); the
# host must allow unprivileged user namespaces (on Ubuntu 24.04 and later:
# sysctl kernel.apparmor_restrict_unprivileged_userns=0, or sax's AppArmor
# profile for rootlesskit loaded on the host).
# VM=1 also checks saxvm (docker run --isolation vm) as installed: from the
# tarball, or from the sax-vm package next to PACKAGE; GUEST_KERNEL=VERSION
# checks the VM's kernel. Needs /dev/kvm on the host.
# BASE_MIRROR=HOST pulls the distribution's image from a Docker Hub mirror
# (mirror.gcr.io) first, for when Docker Hub refuses the host.
set -eu

distro=${1:?usage: test-distro.sh ubuntu|fedora|arch PACKAGE}
pkg=${2:?usage: test-distro.sh ubuntu|fedora|arch PACKAGE}
root=$(cd "$(dirname "$0")/../.." && pwd)
name=sax-distro-$distro
image=sax-distro-test:$distro

# The suite's client tools and registry, the same on every distribution.
docker_version=29.10.2
docker_sha=6813af07af22b513006ef8c5a06ce9de8e19342274fdd300999ebd11ef5501d9
compose_version=5.8.1
compose_sha=cf2713394ca63900da5d00e0be12045634cea93a504e1ab2f2ae24eed7f2d359
buildx_version=0.39.1
buildx_sha=903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4
registry_version=3.1.4
registry_sha=e8bca42afb26203cab3c82dff2fafdc043d8d7e58e01171fa1726162a4f7d24e

case $distro in
ubuntu)
	base=ubuntu:24.04
	pkgs='apt-get -o Acquire::Retries=5 update && DEBIAN_FRONTEND=noninteractive apt-get -o Acquire::Retries=5 install -y --no-install-recommends systemd systemd-sysv libpam-systemd dbus containerd iptables iproute2 uidmap slirp4netns curl ca-certificates && apt-get clean'
	;;
fedora)
	base=fedora:43
	pkgs='dnf -y install systemd systemd-pam slirp4netns iproute containerd iptables-nft curl tar gzip shadow-utils procps-ng && dnf clean all'
	;;
arch)
	base=archlinux:latest
	pkgs='pacman -Syu --noconfirm --needed containerd iptables-nft iproute2 slirp4netns curl tar gzip && pacman -Scc --noconfirm'
	;;
*) echo "test-distro.sh: unknown distribution $distro (ubuntu, fedora, arch)" >&2; exit 2 ;;
esac

if [ -n "${BASE_MIRROR:-}" ]; then
	docker pull -q "$BASE_MIRROR/library/$base" >/dev/null
	docker tag "$BASE_MIRROR/library/$base" "$base"
fi

ctx=$(mktemp -d)
trap 'rm -rf "$ctx"' EXIT
cat >"$ctx/Dockerfile" <<EOF
FROM $base
RUN $pkgs
# newuidmap/newgidmap keep their file capabilities on a real install, not
# in these image layers: make them setuid root, their classic packaging
RUN chmod u+s /usr/bin/newuidmap /usr/bin/newgidmap
RUN set -e; cd /tmp; \
  curl -fsSL --retry 5 --retry-all-errors -o d.tgz https://download.docker.com/linux/static/stable/x86_64/docker-$docker_version.tgz; \
  echo "$docker_sha  d.tgz" | sha256sum -c -; tar -xzf d.tgz docker/docker; mv docker/docker /usr/local/bin/; \
  mkdir -p /usr/local/lib/docker/cli-plugins; cd /usr/local/lib/docker/cli-plugins; \
  curl -fsSL --retry 5 --retry-all-errors -o docker-compose https://github.com/docker/compose/releases/download/v$compose_version/docker-compose-linux-x86_64; \
  echo "$compose_sha  docker-compose" | sha256sum -c -; \
  curl -fsSL --retry 5 --retry-all-errors -o docker-buildx https://github.com/docker/buildx/releases/download/v$buildx_version/buildx-v$buildx_version.linux-amd64; \
  echo "$buildx_sha  docker-buildx" | sha256sum -c -; chmod +x docker-compose docker-buildx; \
  cd /tmp; curl -fsSL --retry 5 --retry-all-errors -o r.tgz https://github.com/distribution/distribution/releases/download/v$registry_version/registry_${registry_version}_linux_amd64.tar.gz; \
  echo "$registry_sha  r.tgz" | sha256sum -c -; tar -xzf r.tgz registry; mv registry /usr/local/bin/; rm -rf /tmp/*
STOPSIGNAL SIGRTMIN+3
CMD ["/usr/lib/systemd/systemd"]
EOF
# a distribution's mirrors fail now and then (apt exit 100 on one runner,
# fine on the next): retry, and show the build's output when it still fails
built=
for try in 1 2 3; do
	if docker build -q -t "$image" "$ctx" >/dev/null 2>"$ctx/build.log"; then
		built=1
		break
	fi
	echo "test-distro.sh: building the $distro image failed (try $try of 3)" >&2
	sleep $((try * 15))
done
if [ -z "$built" ]; then
	docker build --progress plain -t "$image" "$ctx" >&2 || exit 1
fi

docker rm -f -v "$name" >/dev/null 2>&1 || true
# containerd and BuildKit need a real filesystem (overlay on overlay fails):
# their state goes in anonymous volumes, removed with the container
docker run -d --name "$name" --privileged --cgroupns=private \
	--tmpfs /run --tmpfs /tmp \
	--mount type=volume,dst=/var/lib/containerd --mount type=volume,dst=/var/lib/sax --mount type=volume,dst=/home \
	"$image" >/dev/null
cleanup() {
	rm -rf "$ctx"
	if [ "${KEEP:-}" = 1 ]; then
		echo "kept $name (docker exec -it $name bash)"
	else
		docker rm -f -v "$name" >/dev/null 2>&1 || true
	fi
}
trap cleanup EXIT

inside() { docker exec "$name" sh -c "$*"; }
i=0
until inside 'systemctl is-system-running 2>/dev/null | grep -Eq "running|degraded"' || [ $i -ge 60 ]; do
	sleep 1
	i=$((i + 1))
done

dir=$(dirname "$pkg")
# core_check: the core alone has no module, and leaves updates to the
# package manager
core_check() {
	inside 'sax plugin | grep -Eq "^term +- " && sax plugin | grep -Eq "^cm +- "' ||
		{ echo "== $distro: the core package carries modules"; inside 'sax plugin'; exit 1; }
	inside "sax update 2>&1 | grep -q '$1'" ||
		{ echo "== $distro: sax update doesn't point at the package manager"; inside 'sax update'; exit 1; }
}
case $pkg in
*.deb)
	docker cp "$pkg" "$name:/root/sax.deb" # docker cp can't write into a tmpfs
	for m in term cm k; do docker cp "$(ls "$dir"/sax-${m}_*.deb)" "$name:/root/sax-$m.deb"; done
	inside 'apt-get install -y /root/sax.deb'
	core_check 'apt-get install --only-upgrade sax'
	inside 'apt-get install -y /root/sax-term.deb /root/sax-cm.deb /root/sax-k.deb'
	;;
*.rpm)
	docker cp "$pkg" "$name:/root/sax.rpm"
	for m in term cm k; do docker cp "$(ls "$dir"/sax-$m-[0-9]*.rpm)" "$name:/root/sax-$m.rpm"; done
	inside 'dnf install -y /root/sax.rpm'
	core_check 'dnf upgrade sax'
	inside 'dnf install -y /root/sax-term.rpm /root/sax-cm.rpm /root/sax-k.rpm'
	;;
*.tar.gz)
	docker cp "$pkg" "$name:/root/sax.tar.gz"
	inside 'mkdir -p /opt/sax && tar -xzf /root/sax.tar.gz -C /opt/sax --strip-components=1 && /opt/sax/install.sh'
	;;
*) echo "test-distro.sh: $pkg is not a .tar.gz, .deb or .rpm" >&2; exit 2 ;;
esac
docker cp "$root/engine/compat/cli-suite.sh" "$name:/usr/local/bin/cli-suite.sh"
# the modules are installed, next to the core
inside 'sax plugin | grep -Eq "^term +v" && sax plugin | grep -Eq "^cm +v"' ||
	{ echo "== $distro: the core doesn't find its modules"; inside 'sax plugin; ls -la /usr/libexec/sax /usr/local/libexec/sax 2>&1'; exit 1; }
inside 'sax cm machine status'
inside 'sxcm machine status && sxvm --version && sxp --help >/dev/null' # the short names (vm comes later)
inside 'sxk version | grep -q "^sxk v" && sax k version | grep -q "^sax k v"' ||
	{ echo "== $distro: the k module doesn't run"; inside 'sax plugin; sxk version'; exit 1; }
# a user in the sax group, not root, reaches the engine and BuildKit
inside 'useradd -m -G sax saxuser && su saxuser -c "sax cm machine status && DOCKER_HOST=unix:///run/sax/engine.sock docker version --format {{.Server.Version}} && ls -l /run/sax/buildkit/buildkitd.sock"' ||
	{ echo "== $distro: a sax group member can't use the engine"; inside 'ls -la /run/sax /run/sax/buildkit'; exit 1; }
inside 'mkdir -p /var/lib/registry && printf "version: 0.1\nstorage:\n  filesystem:\n    rootdirectory: /var/lib/registry\nhttp:\n  addr: 127.0.0.1:5000\n" > /etc/registry.yml && systemd-run --unit sax-test-registry /usr/local/bin/registry serve /etc/registry.yml >/dev/null'

# rootless_up starts saxuser's rootless engine, and the suite's registry in
# its network namespace (where the engine reaches localhost:5000)
rootless_up() {
	# the user's systemd (linger), then the unit through its private socket
	inside 'loginctl enable-linger saxuser && u=$(id -u saxuser) && i=0; until systemctl is-active -q user@$u.service || [ $i -ge 30 ]; do sleep 1; i=$((i+1)); done'
	inside 'runuser -u saxuser -- env XDG_RUNTIME_DIR=/run/user/$(id -u saxuser) systemctl --user enable --now sax-rootless.service' >/dev/null
	inside 'r=/run/user/$(id -u saxuser)/sax; i=0; until [ -S $r/engine.sock ] || [ $i -ge 60 ]; do sleep 1; i=$((i+1)); done; [ -S $r/engine.sock ]' ||
		{ echo "== $distro: the rootless engine did not start"; inside 'journalctl _UID=$(id -u saxuser) -n 40 --no-pager'; exit 1; }
	inside 'sed "s#/var/lib/registry#/tmp/registry#" /etc/registry.yml >/tmp/registry-rootless.yml'
	inside 'runuser -u saxuser -- sh -c "cd /tmp && nohup nsenter -U --preserve-credentials -m -n -t \$(cat /run/user/\$(id -u)/sax/rootlesskit/child_pid) /usr/local/bin/registry serve /tmp/registry-rootless.yml >/tmp/registry.log 2>&1 &"'
}

# vm_check installs saxvm (unless the tarball did) and runs a container in
# its own VM on the distribution's containerd
vm_check() {
	case $pkg in
	*.deb) vmpkg=$(ls "$(dirname "$pkg")"/sax-vm_*.deb) && docker cp "$vmpkg" "$name:/root/sax-vm.deb" && inside 'apt-get install -y /root/sax-vm.deb >/dev/null' ;;
	*.rpm) vmpkg=$(ls "$(dirname "$pkg")"/sax-vm-[0-9]*.rpm) && docker cp "$vmpkg" "$name:/root/sax-vm.rpm" && inside 'dnf install -y /root/sax-vm.rpm >/dev/null' ;;
	esac
	inside 'export DOCKER_HOST=unix:///run/sax/engine.sock; i=0; until docker info --format "{{json .Runtimes}}" 2>/dev/null | grep -q saxvm || [ $i -ge 30 ]; do sleep 1; i=$((i+1)); done' || true
	if guest=$(inside 'DOCKER_HOST=unix:///run/sax/engine.sock docker run --rm --isolation vm alpine:3.22 uname -r' 2>/tmp/vm-$$.log) &&
		{ [ -z "${GUEST_KERNEL:-}" ] || [ "$guest" = "$GUEST_KERNEL" ]; }; then
		echo "== $distro: saxvm works (guest kernel $guest)"
		rm -f /tmp/vm-$$.log
	else
		echo "== $distro: saxvm FAILED (guest kernel '${guest:-}', want '${GUEST_KERNEL:-any}')"
		cat /tmp/vm-$$.log
		rm -f /tmp/vm-$$.log
		inside 'journalctl -u sax-engine -n 20 --no-pager; journalctl -u containerd -n 30 --no-pager'
		exit 1
	fi
}

# restart_check: a published port answers across an engine restart and an
# engine crash, its socket kept in the unit's descriptor store; each curl
# runs right after the engine went away, so a closed port would refuse it.
restart_check() {
	if inside 'set -e; export DOCKER_HOST=unix:///run/sax/engine.sock
		docker run -d --name keepport -p 18080:80 nginx:1.27-alpine sh -c "echo kept > /usr/share/nginx/html/index.html && exec nginx -g \"daemon off;\"" >/dev/null
		i=0; until curl -fsS --max-time 2 http://127.0.0.1:18080/ >/dev/null 2>&1 || [ $i -ge 30 ]; do sleep 1; i=$((i+1)); done
		test "$(curl -fsS --max-time 5 http://127.0.0.1:18080/)" = kept || { echo "the test container does not answer"; docker logs keepport; exit 1; }
		journalctl -u sax-engine.service --no-pager | grep -q "kept in systemd" || { echo "the engine does not keep its ports"; exit 1; }
		pid=$(docker inspect -f {{.State.Pid}} keepport)
		for how in restart crash; do
			before=$(systemctl show -p MainPID --value sax-engine.service)
			if [ $how = restart ]; then systemctl restart sax-engine.service; else systemctl kill -s KILL sax-engine.service; fi
			test "$(curl -fsS --max-time 30 http://127.0.0.1:18080/)" = kept || { echo "port lost across the $how"; exit 1; }
			i=0; until [ "$(systemctl show -p MainPID --value sax-engine.service)" != "$before" ] && docker version >/dev/null 2>&1 || [ $i -ge 30 ]; do sleep 1; i=$((i+1)); done
			test "$(systemctl show -p MainPID --value sax-engine.service)" != "$before" || { echo "the engine did not $how"; exit 1; }
		done
		test "$(docker inspect -f {{.State.Pid}} keepport)" = "$pid" || { echo "the container did not survive"; exit 1; }
		test "$(curl -fsS --max-time 5 http://127.0.0.1:18080/)" = kept
		docker rm -f keepport >/dev/null' >/tmp/restart-$$.log 2>&1; then
		echo "== $distro: published ports survive engine restarts and crashes"
		rm -f /tmp/restart-$$.log
	else
		echo "== $distro: published ports across engine restarts FAILED"
		cat /tmp/restart-$$.log
		inside 'journalctl -u sax-engine.service --no-pager | tail -40' || true
		rm -f /tmp/restart-$$.log
		exit 1
	fi
}

# rollout_check: sax cmm up --rollout replaces a published, health-checked
# service while a client keeps asking it: no request may fail.
rollout_check() {
	if docker exec -i "$name" sh -s >/tmp/rollout-$$.log 2>&1 <<'ROLLOUT'; then
set -e
export DOCKER_HOST=unix:///run/sax/engine.sock
mkdir -p /srv/roll && cd /srv/roll
cat > compose.yaml <<'YAML'
services:
  web:
    image: nginx:1.27-alpine
    command: ["sh", "-c", "echo $$V > /usr/share/nginx/html/index.html && exec nginx -g 'daemon off;'"]
    environment: [V=one]
    ports: ["18081:80"]
    healthcheck: {test: ["CMD", "wget", "-qO-", "http://127.0.0.1/"], interval: 1s, retries: 3}
YAML
sax cmm -p roll up -d --wait
test "$(curl -fsS --max-time 5 http://127.0.0.1:18081/)" = one
( while [ ! -e /tmp/roll.stop ]; do curl -fsS --max-time 5 http://127.0.0.1:18081/ || echo FAIL; sleep 0.05; done ) >/tmp/roll.out 2>&1 &
sed -i 's/V=one/V=two/' compose.yaml
sax cmm -p roll up --rollout
sleep 2
touch /tmp/roll.stop
wait
echo "requests: $(wc -l </tmp/roll.out), answers: $(sort /tmp/roll.out | uniq -c | tr '\n' ' ')"
if grep -q FAIL /tmp/roll.out; then echo "a request failed during the rollout"; exit 1; fi
test "$(tail -n 1 /tmp/roll.out)" = two
test "$(docker ps -q --filter name=roll-web | wc -l)" = 1
test "$(docker inspect -f '{{.Name}}' roll-web-1)" = /roll-web-1
sax cmm -p roll down
ROLLOUT
		echo "== $distro: sax cmm up --rollout replaced a service with no failed request ($(grep requests: /tmp/rollout-$$.log))"
		rm -f /tmp/rollout-$$.log
	else
		echo "== $distro: sax cmm up --rollout FAILED"
		cat /tmp/rollout-$$.log
		rm -f /tmp/rollout-$$.log
		exit 1
	fi
}

mode=
suite='DOCKER_HOST=unix:///run/sax/engine.sock BUILDKIT_ADDR=unix:///run/sax/buildkit/buildkitd.sock SAX_BUILD=$(command -v sax-build) bash -x /usr/local/bin/cli-suite.sh > /tmp/suite.log 2>&1'
if [ "${ROOTLESS:-}" = 1 ]; then
	mode=", rootless"
	rootless_up
	run=/run/user/$(inside 'id -u saxuser')/sax
	suite="runuser -u saxuser -- env DOCKER_HOST=unix://$run/engine.sock BUILDKIT_ADDR=unix://$run/buildkit/buildkitd.sock SAX_BUILD=\$(command -v sax-build) HOME=/home/saxuser bash -x /usr/local/bin/cli-suite.sh > /tmp/suite.log 2>&1"
fi

echo "== $distro ($(basename "$pkg")$mode): $(inside '. /etc/os-release; echo $PRETTY_NAME'), containerd $(inside 'containerd --version | cut -d" " -f3')"
if inside "$suite"; then
	echo "== $distro: suite passed"
	# sax cmm systemd: the project comes up with its unit and stops with it
	# (rootless: a user unit on the user's engine)
	if [ "${ROOTLESS:-}" = 1 ]; then
		unit_check() {
			docker exec -i "$name" sh -c 'runuser -u saxuser -- env XDG_RUNTIME_DIR=/run/user/$(id -u saxuser) HOME=/home/saxuser sh -s' <<'UNIT'
set -e
export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/sax/engine.sock
mkdir -p "$HOME/unit test" "$HOME/.config/systemd/user" && cd "$HOME/unit test"
printf 'services:\n  web:\n    image: alpine:3.22\n    command: sleep 600\n' > compose.yaml
sax cmm -p unittest systemd --user -o "$HOME/.config/systemd/user"
# (the rootful check verifies the unit's syntax; verify --user needs a user bus)
systemctl --user daemon-reload
systemctl --user enable --now sax-cmm-unittest
cd /
test "$(docker inspect -f '{{.State.Running}}' unittest-web-1)" = true
systemctl --user stop sax-cmm-unittest
test "$(docker inspect -f '{{.State.Running}}' unittest-web-1)" = false
UNIT
		}
	else
		# with --backup: the timer's service backs up the project's volume
		unit_check() {
			inside 'export DOCKER_HOST=unix:///run/sax/engine.sock; mkdir -p "/srv/unit test" && cd "/srv/unit test" &&
				printf "services:\n  web:\n    image: alpine:3.22\n    command: sleep 600\n    volumes: [data:/data]\nvolumes:\n  data: {}\n" > compose.yaml &&
				sax cmm -p unittest systemd -o /etc/systemd/system --backup daily --backup-dir /srv/backups &&
				u=/etc/systemd/system/sax-cmm-unittest && systemd-analyze verify $u.service $u-backup.service $u-backup.timer &&
				systemctl daemon-reload && systemctl enable --now sax-cmm-unittest sax-cmm-unittest-backup.timer && cd / &&
				test "$(docker inspect -f {{.State.Running}} unittest-web-1)" = true &&
				docker exec unittest-web-1 sh -c "echo kept > /data/f" &&
				systemctl start sax-cmm-unittest-backup.service &&
				tar -xzOf /srv/backups/unittest/unittest_data-*.tar.gz f | grep -qx kept &&
				test "$(docker inspect -f {{.State.Running}} unittest-web-1)" = true &&
				systemctl stop sax-cmm-unittest && test "$(docker inspect -f {{.State.Running}} unittest-web-1)" = false'
		}
	fi
	if unit_check >/tmp/unit-$$.log 2>&1; then
		echo "== $distro: sax cmm systemd unit works"
	else
		echo "== $distro: sax cmm systemd unit FAILED"
		cat /tmp/unit-$$.log
		rm -f /tmp/unit-$$.log
		exit 1
	fi
	rm -f /tmp/unit-$$.log
	# sax-monitor.service: as its dynamic user in the sax group, it reaches
	# the engine and serves /health
	if [ "${ROOTLESS:-}" != 1 ]; then
		if inside 'install -d /etc/sax && printf "SAX_MONITOR_DISK_MIN_PERCENT=0\nSAX_MONITOR_DISK_MIN_FREE=0\n" > /etc/sax/monitor.env &&
			systemctl start sax-monitor && i=0 && until curl -s http://127.0.0.1:9419/health | grep -q "\"engine\":\"up\"" || [ $i -ge 30 ]; do sleep 0.5; i=$((i+1)); done &&
			curl -s http://127.0.0.1:9419/health | grep -q "\"engine\":\"up\"" && curl -fsS http://127.0.0.1:9419/metrics | grep -q "^sax_engine_up 1" &&
			systemctl stop sax-monitor' >/tmp/mon-$$.log 2>&1; then
			echo "== $distro: sax-monitor service works"
		else
			echo "== $distro: sax-monitor service FAILED"
			cat /tmp/mon-$$.log
			inside 'journalctl -u sax-monitor -n 30 --no-pager'
			rm -f /tmp/mon-$$.log
			exit 1
		fi
		rm -f /tmp/mon-$$.log
	fi
	[ "${ROOTLESS:-}" = 1 ] || restart_check
	[ "${ROOTLESS:-}" = 1 ] || rollout_check
	[ "${VM:-}" != 1 ] || vm_check
else
	echo "== $distro: suite FAILED; last lines:"
	inside 'tail -25 /tmp/suite.log; journalctl -u sax-engine -n 20 --no-pager; journalctl _UID=$(id -u saxuser) -n 30 --no-pager'
	exit 1
fi
