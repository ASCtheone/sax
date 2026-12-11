#!/bin/sh
# Installs sax and its container engine on this Linux host (run as root):
#   sudo ./install.sh [--prefix /usr/local]
#   sudo ./install.sh --uninstall [--purge]   (--purge: also images, containers, volumes)
# The engine uses the system containerd. Members of the sax group can use it
# (sax cmm, sax cm build, docker with DOCKER_HOST=unix:///run/sax/engine.sock).
set -eu

prefix=/usr/local
action=install
purge=0
while [ $# -gt 0 ]; do
	case $1 in
	--prefix) prefix=$2; shift ;;
	--prefix=*) prefix=${1#*=} ;;
	--uninstall) action=uninstall ;;
	--purge) purge=1 ;;
	-h|--help) sed -n '2,6p' "$0"; exit 0 ;;
	*) echo "install.sh: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

here=$(cd "$(dirname "$0")" && pwd)
libexec=$prefix/libexec/sax
units=/etc/systemd/system

die() { echo "install.sh: $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die "run as root (sudo $0)"
command -v systemctl >/dev/null || die "systemd is required"

uninstall() {
	systemctl disable --now sax-engine.service sax-buildkitd.service 2>/dev/null || true
	rm -f "$units/sax-engine.service" "$units/sax-buildkitd.service"
	systemctl daemon-reload
	rm -rf "$libexec"
	rm -f "$prefix/bin/sax-build"
	echo "removed the sax engine; $prefix/bin/sax is left in place"
	if [ $purge = 1 ]; then
		rm -rf /var/lib/sax /run/sax
		command -v ctr >/dev/null && echo "containerd still holds sax's images: ctr -n sax images ls"
		echo "removed /var/lib/sax"
	fi
}

install_all() {
	systemctl cat containerd.service >/dev/null 2>&1 ||
		die "containerd is not installed: apt install containerd | dnf install containerd | pacman -S containerd"
	command -v iptables >/dev/null || die "iptables is required (container networks)"

	getent group sax >/dev/null || groupadd --system sax
	install -d "$prefix/bin" "$libexec/cni"
	install -m 0755 "$here/bin/sax" "$here/bin/sax-build" "$prefix/bin/"
	install -m 0755 "$here/libexec/sax-engine" "$here/libexec/buildkitd" "$libexec/"
	install -m 0755 "$here"/libexec/cni/* "$libexec/cni/"
	for u in sax-engine.service sax-buildkitd.service; do
		sed "s#@LIBEXEC@#$libexec#g" "$here/$u" >"$units/$u"
		chmod 0644 "$units/$u"
	done
	install -d -m 0711 /var/lib/sax
	systemctl daemon-reload
	# containerd may be shared (Docker uses it too): start it, never restart it
	systemctl enable --now containerd.service >/dev/null 2>&1 || true
	systemctl enable sax-buildkitd.service sax-engine.service
	systemctl restart sax-buildkitd.service sax-engine.service

	i=0
	until [ -S /run/sax/engine.sock ] || [ $i -ge 50 ]; do sleep 0.2; i=$((i + 1)); done
	[ -S /run/sax/engine.sock ] || die "sax-engine did not start: journalctl -u sax-engine"
	echo "sax engine running: unix:///run/sax/engine.sock"
	user=${SUDO_USER:-}
	if [ -n "$user" ] && ! id -nG "$user" | tr ' ' '\n' | grep -qx sax; then
		echo "to use it as $user: sudo usermod -aG sax $user (then log in again)"
	fi
}

case $action in
install) install_all ;;
uninstall) uninstall ;;
esac
