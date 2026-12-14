# Sourced by packaging/saxvm/build-assets.sh and machine/kernel/build.sh:
# the kernel source and the image both build it in, pinned.
kernel_version=6.18.68
# checked against the kernel.org stable signing key (Greg Kroah-Hartman,
# 647F28654894E3BD457199BE38DBBDC86092693E) when pinned
kernel_sha=9d7f704852de64d324b3583de3c639762895dfb4a00ef788a7109ac6591e340b
kernel_url=https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-$kernel_version.tar.xz
debian=debian:trixie-20261123@sha256:3cda3ca472ce45507a5109c6a3907093e24d9ae67d55954c9a07a45665dafba2

# fetch URL FILE SHA256
fetch() {
	curl -fsSL --retry 5 --retry-all-errors -o "$2" "$1"
	echo "$3  $2" | sha256sum -c - >/dev/null || { echo "$0: $1: wrong sha256" >&2; exit 1; }
}
