#!/bin/sh
# Builds saxvm's VM parts for one architecture into OUTDIR:
#   vmlinux           the guest kernel (kernel.config + kernel-ARCH.config),
#                     and vmlinux.config, its full configuration
#   virtiofsd         static, from its crates.io release
#   cloud-hypervisor  Cloud Hypervisor's static release binary
#   VERSIONS          what was built, for which arch, and where the sources are
# Every source is pinned by version and sha256 (the kernel tarball's hash was
# taken after checking its kernel.org signature), and the build images by
# digest; the toolchains come from those images' distribution packages. The
# builds run in Docker containers of ARCH, so arm64 builds natively on an
# arm64 host (or slowly under QEMU).
#   packaging/saxvm/build-assets.sh [amd64|arm64] [outdir]
set -eu

arch=${1:-amd64}
out=${2:-dist/saxvm-$arch}
here=$(cd "$(dirname "$0")" && pwd)

kernel_version=6.18.68
kernel_sha=9d7f704852de64d324b3583de3c639762895dfb4a00ef788a7109ac6591e340b
virtiofsd_version=1.15.0
virtiofsd_sha=aeac41b813d490bb11941595b0ba09e49b8884dbe0d47f5df2fd891c8e0ecace
clh_version=55.0
# build images: Debian for the kernel, Alpine (musl) for a static virtiofsd
debian=debian:trixie-20261123@sha256:3cda3ca472ce45507a5109c6a3907093e24d9ae67d55954c9a07a45665dafba2
rust=rust:1.100.1-alpine3.22@sha256:419cec9d3164c20ff947f01dc63ac3f0c826d8dadb04946099353b05526ebfb5
case $arch in
amd64)
	clh=cloud-hypervisor-static
	clh_sha=ce7133bf535ed5a4e2a63ea1f26025445a5b1241f73ddfb81ff2fbcb2e803a59
	ktarget=vmlinux kimage=vmlinux rtarget=x86_64-unknown-linux-musl ;;
arm64)
	clh=cloud-hypervisor-static-aarch64
	clh_sha=446de7552dacc83bc86d1137e7ffa7c2d204cdda4850eac4f2d2666d63c0f697
	ktarget=Image kimage=arch/arm64/boot/Image rtarget=aarch64-unknown-linux-musl ;;
*) echo "build-assets.sh: unsupported arch $arch" >&2; exit 2 ;;
esac

mkdir -p "$out"
out=$(cd "$out" && pwd)
# under TMPDIR on macOS too (its mktemp ignores TMPDIR without a template):
# with Docker in a VM, TMPDIR must be in a directory the VM shares
work=$(mktemp -d "${TMPDIR:-/tmp}/saxvm-assets.XXXXXX")
trap 'rm -rf "$work"' EXIT

# fetch URL FILE SHA256
fetch() {
	curl -fsSL --retry 5 --retry-all-errors -o "$2" "$1"
	echo "$3  $2" | sha256sum -c - >/dev/null || { echo "build-assets.sh: $1: wrong sha256" >&2; exit 1; }
}

# --- Cloud Hypervisor
fetch "https://github.com/cloud-hypervisor/cloud-hypervisor/releases/download/v$clh_version/$clh" "$work/cloud-hypervisor" "$clh_sha"
install -m 0755 "$work/cloud-hypervisor" "$out/cloud-hypervisor"

# --- kernel
fetch "https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-$kernel_version.tar.xz" "$work/linux.tar.xz" "$kernel_sha"
cat "$here/kernel.config" "$here/kernel-$arch.config" >"$work/fragment.config"
# (each build runs in the container's own filesystem: a VM's share of a
# macOS folder can't hold a kernel tree; it hands its results back to the
# caller, even when it fails)
owner="$(id -u):$(id -g)"
docker run --rm --platform "linux/$arch" -v "$work:/w" -w /w "$debian" sh -euc "
	trap 'chown -R $owner /w' EXIT
	apt-get -qq update >/dev/null
	apt-get -qq install -y --no-install-recommends build-essential bc bison flex libelf-dev xz-utils >/dev/null
	mkdir /build && tar -xJf linux.tar.xz -C /build
	cd /build/linux-$kernel_version
	make -s KCONFIG_ALLCONFIG=/w/fragment.config allnoconfig
	missing=\$(grep '=y\$' /w/fragment.config | while read -r o; do grep -qx \"\$o\" .config || echo \"\$o\"; done)
	[ -z \"\$missing\" ] || { echo \"kernel options that did not survive allnoconfig:\"; echo \"\$missing\"; exit 1; }
	make -s -j\$(nproc) $ktarget
	cp $kimage /w/vmlinux
	cp .config /w/kernel.config.full
"
install -m 0644 "$work/vmlinux" "$out/vmlinux"
install -m 0644 "$work/kernel.config.full" "$out/vmlinux.config"

# --- virtiofsd (Rust's musl targets link statically)
fetch "https://static.crates.io/crates/virtiofsd/virtiofsd-$virtiofsd_version.crate" "$work/virtiofsd.crate" "$virtiofsd_sha"
docker run --rm --platform "linux/$arch" -v "$work:/w" -w /w "$rust" sh -euc "
	trap 'chown -R $owner /w' EXIT
	apk add -q binutils musl-dev libseccomp-dev libseccomp-static libcap-ng-dev libcap-ng-static
	mkdir /build && tar -xzf virtiofsd.crate -C /build
	cd /build/virtiofsd-$virtiofsd_version
	LIBSECCOMP_LINK_TYPE=static LIBSECCOMP_LIB_PATH=/usr/lib \
	LIBCAPNG_LINK_TYPE=static LIBCAPNG_LIB_PATH=/usr/lib \
		cargo build -q --release --locked --target $rtarget
	cp target/$rtarget/release/virtiofsd /w/virtiofsd
	! readelf -l /w/virtiofsd | grep -q 'program interpreter' || { echo 'virtiofsd is not static'; exit 1; }
"
install -m 0755 "$work/virtiofsd" "$out/virtiofsd"

cat >"$out/VERSIONS" <<EOF
arch $arch
kernel $kernel_version https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-$kernel_version.tar.xz (configuration: vmlinux.config)
virtiofsd $virtiofsd_version https://static.crates.io/crates/virtiofsd/virtiofsd-$virtiofsd_version.crate
cloud-hypervisor $clh_version https://github.com/cloud-hypervisor/cloud-hypervisor/releases/tag/v$clh_version
EOF
ls -l "$out"
