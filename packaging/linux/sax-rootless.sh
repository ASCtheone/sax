#!/bin/sh
# sax-rootless.sh: the sax engine without root, for one user.
#
# rootlesskit makes a user namespace (the user's subordinate IDs), a mount
# namespace and a network namespace; inside it, as the namespace's root,
# this script starts containerd, BuildKit and the engine. Their state is
# the user's: $XDG_DATA_HOME/sax (images, containers, volumes) and
# $XDG_RUNTIME_DIR/sax (sockets). Published ports reach the host through
# rootlesskit's port driver.
#
#   DOCKER_HOST=unix://$XDG_RUNTIME_DIR/sax/engine.sock
#
# Run it as the sax-rootless.service user unit, or by hand. Environment:
#   SAX_ROOTLESS_NET  rootlesskit network driver: slirp4netns, pasta, or
#                     gvisor-tap-vsock (built in; the default when neither
#                     binary is installed)
#   SAX_ROOTLESSKIT   the rootlesskit binary
set -eu

libexec=$(cd "$(dirname "$0")" && pwd)
: "${XDG_RUNTIME_DIR:?XDG_RUNTIME_DIR is not set: log in as the user (not su), or use the systemd user unit}"
data=${XDG_DATA_HOME:-$HOME/.local/share}/sax
run=$XDG_RUNTIME_DIR/sax

find_bin() {
	for b in "$@"; do
		if [ -x "$libexec/$b" ]; then
			echo "$libexec/$b"
			return
		fi
		if command -v "$b" >/dev/null 2>&1; then
			command -v "$b"
			return
		fi
	done
	return 1
}

child() {
	# /run and /etc are rootlesskit's copies (tmpfs with links to the
	# host's entries): replace what containerd and iptables write to
	rm -rf /run/containerd /run/sax /run/xtables.lock /run/netns
	mkdir -p /run/containerd /run/sax "$data/containerd" "$data/engine" "$data/buildkit" "$run/buildkit"
	cat >/run/containerd/config.toml <<EOF
version = 3
root = "$data/containerd"
state = "/run/containerd"
disabled_plugins = ["io.containerd.grpc.v1.cri", "io.containerd.cri.v1.runtime", "io.containerd.cri.v1.images"]
[grpc]
  address = "/run/containerd/containerd.sock"
EOF
	containerd=$(find_bin containerd) || { echo "sax-rootless: containerd is not installed" >&2; exit 1; }
	"$containerd" --config /run/containerd/config.toml &
	pids=$!
	trap 'kill $pids 2>/dev/null; wait' EXIT INT TERM
	i=0
	until [ -S /run/containerd/containerd.sock ]; do
		i=$((i + 1))
		[ $i -lt 100 ] || { echo "sax-rootless: containerd did not start" >&2; exit 1; }
		sleep 0.1
	done
	"$libexec/buildkitd" --addr "unix://$run/buildkit/buildkitd.sock" --root "$data/buildkit" \
		--rootless --oci-worker=false --containerd-worker=true \
		--containerd-worker-addr=/run/containerd/containerd.sock \
		--containerd-worker-namespace=sax --containerd-worker-net=host \
		--allow-insecure-entitlement=network.host &
	pids="$pids $!"
	"$libexec/sax-engine" --listen "$run/engine.sock" \
		--containerd /run/containerd/containerd.sock --namespace sax \
		--root "$data/engine" --run /run/sax --cni-bin "$libexec/cni" \
		--buildkit "unix://$run/buildkit/buildkitd.sock" &
	pids="$pids $!"
	wait $!
}

if [ "${_SAX_ROOTLESS_CHILD:-}" = 1 ]; then
	child
	exit
fi

if [ "$(id -u)" = 0 ]; then
	echo "sax-rootless: run as a user: root has the sax-engine service" >&2
	exit 1
fi
rootlesskit=${SAX_ROOTLESSKIT:-$(find_bin rootlesskit)} || { echo "sax-rootless: rootlesskit is not installed" >&2; exit 1; }
net=${SAX_ROOTLESS_NET:-}
if [ -z "$net" ]; then
	net=gvisor-tap-vsock
	for n in slirp4netns pasta; do # pasta: rootlesskit needs a very recent one
		if command -v $n >/dev/null 2>&1; then
			net=$n
			break
		fi
	done
fi
if ! command -v newuidmap >/dev/null 2>&1 || ! command -v newgidmap >/dev/null 2>&1; then
	echo "sax-rootless: newuidmap and newgidmap are required: apt install uidmap | dnf install shadow-utils | pacman -S shadow" >&2
	exit 1
fi
if ! grep -q "^$(id -un):" /etc/subuid 2>/dev/null; then
	echo "sax-rootless: $(id -un) has no subordinate user IDs in /etc/subuid: sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 $(id -un)" >&2
	exit 1
fi
loopback=--disable-host-loopback # containers can't reach the host's 127.0.0.1
# pasta forwards the ports bound in the namespace itself; with the others
# the engine exposes each published port through rootlesskit's API
ports=builtin
[ "$net" != pasta ] || ports=implicit
if [ "$net" = gvisor-tap-vsock ]; then
	loopback= # not supported there (rootlesskit 3.4)
	echo "sax-rootless: neither pasta nor slirp4netns is installed: using gvisor-tap-vsock, where containers can reach services on this host's 127.0.0.1 (install slirp4netns to prevent that)" >&2
fi
mkdir -p "$run"
rm -rf "$run/rootlesskit"
export _SAX_ROOTLESS_CHILD=1
# --cgroupns with --evacuate-cgroup2: the unit's delegated cgroup is the
# namespace's root, so the engine sets container limits under it
exec "$rootlesskit" --state-dir="$run/rootlesskit" --net="$net" --mtu=1500 \
	$loopback --port-driver=$ports \
	--copy-up=/etc --copy-up=/run --propagation=rslave \
	--pidns --cgroupns --evacuate-cgroup2=rootlesskit \
	"$0" "$@"
