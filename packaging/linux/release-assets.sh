#!/bin/sh
# Builds a release's Linux engine assets for one architecture into OUTDIR,
# with build-tarball.sh --packages:
#   sax-engine-linux-ARCH.tar.gz   the tarball install.sh installs from, under
#                                  a name that stays the same from release to
#                                  release (it unpacks to sax-VERSION-linux-ARCH/)
#   sax_*.deb, sax-*.rpm           the sax, sax-term, sax-cm and sax-k packages
#                                  (and sax-vm, with SAXVM_ASSETS set)
# The release workflow publishes them; the Linux workflow builds them on
# every pull request that touches packaging, without publishing.
#   packaging/linux/release-assets.sh amd64|arm64 [outdir]
set -eu

arch=${1:?usage: release-assets.sh amd64|arm64 [outdir]}
out=${2:-dist}
case $arch in
amd64 | arm64) ;;
*) echo "release-assets.sh: unsupported arch $arch" >&2; exit 2 ;;
esac
here=$(cd "$(dirname "$0")" && pwd)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
"$here/build-tarball.sh" --packages "$arch" "$work" >/dev/null

set -- "$work"/sax-*-linux-"$arch".tar.gz
if [ $# != 1 ] || [ ! -f "$1" ]; then
	echo "release-assets.sh: want one tarball from build-tarball.sh, got: $*" >&2
	exit 1
fi
mkdir -p "$out"
mv "$1" "$out/sax-engine-linux-$arch.tar.gz"
for p in "$work"/*.deb "$work"/*.rpm; do
	[ -f "$p" ] || { echo "release-assets.sh: build-tarball.sh made no deb or rpm" >&2; exit 1; }
	mv "$p" "$out/"
done
ls -1 "$out"
