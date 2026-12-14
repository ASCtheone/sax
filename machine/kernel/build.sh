#!/bin/sh
# Builds the container machine's kernel (the Mac's VM) into OUTDIR:
#   vmlinux         the arm64 Image sax-machine boots
#   vmlinux.config  its configuration (ARCH.config here)
# ARCH.config is a full configuration for the pinned kernel
# (packaging/saxvm/pins.sh): Kata Containers' 6.12 container kernel, moved
# to 6.18 with olddefconfig, plus KVM, so saxvm's VMs run inside the
# machine (nested virtualization), and the legacy iptables tables the
# image's iptables-legacy needs. The build fails if olddefconfig would
# change it: regenerate it after moving the kernel.
#   machine/kernel/build.sh [arm64] [outdir]
set -eu

arch=${1:-arm64}
out=${2:-machine/out/kernel}
here=$(cd "$(dirname "$0")" && pwd)
. "$here/../../packaging/saxvm/pins.sh" # kernel_version, kernel_sha, kernel_url, debian, fetch
case $arch in
arm64) ktarget=Image kimage=arch/arm64/boot/Image ;;
*) echo "machine/kernel/build.sh: unsupported arch $arch" >&2; exit 2 ;;
esac
[ -f "$here/$arch.config" ] || { echo "machine/kernel/build.sh: no $arch.config" >&2; exit 2; }

mkdir -p "$out"
out=$(cd "$out" && pwd)
# under TMPDIR, which Docker in a VM must share (as build-assets.sh)
work=$(mktemp -d "${TMPDIR:-/tmp}/sax-kernel.XXXXXX")
trap 'rm -rf "$work"' EXIT

fetch "$kernel_url" "$work/linux.tar.xz" "$kernel_sha"
cp "$here/$arch.config" "$work/config"
owner="$(id -u):$(id -g)"
docker run --rm --platform "linux/$arch" -v "$work:/w" -w /w "$debian" sh -euc "
	trap 'chown -R $owner /w' EXIT
	apt-get -qq update >/dev/null
	apt-get -qq install -y --no-install-recommends build-essential bc bison flex libelf-dev xz-utils >/dev/null
	mkdir /build && tar -xJf linux.tar.xz -C /build
	cd /build/linux-$kernel_version
	cp /w/config .config
	make -s olddefconfig
	grep -E '^(CONFIG_|# CONFIG_.* is not set)' /w/config | sort >/w/want
	grep -E '^(CONFIG_|# CONFIG_.* is not set)' .config | sort >/w/got
	if ! diff /w/want /w/got >/w/changes; then
		echo 'olddefconfig changes $arch.config: regenerate it for $kernel_version'
		head -20 /w/changes
		exit 1
	fi
	grep -qx CONFIG_KVM=y .config || { echo 'no KVM'; exit 1; }
	make -s -j\$(nproc) $ktarget
	cp $kimage /w/vmlinux
"
install -m 0644 "$work/vmlinux" "$out/vmlinux"
install -m 0644 "$here/$arch.config" "$out/vmlinux.config"
ls -l "$out"
