#!/bin/sh
# Build the WSL 2 distro for sax cm machine on Windows:
#   machine/build-wsl.sh [amd64|arm64] [OUTDIR]
# writes OUTDIR/sax-wsl-ARCH.tar.gz and its .sha256: the guest image's root
# (image/Dockerfile, target wsl) with sax-init and sax-engine. Needs Go and
# docker buildx (or a BuildKit with the Dockerfile frontend).
set -eu
arch=${1:-amd64}
out=${2:-out/wsl}
case $arch in amd64 | arm64) ;; *) echo "build-wsl.sh: unsupported arch $arch" >&2; exit 2 ;; esac
here=$(cd "$(dirname "$0")" && pwd)
root=$(dirname "$here")
mkdir -p "$out"
out=$(cd "$out" && pwd)
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
export CGO_ENABLED=0 GOOS=linux GOARCH="$arch"
(cd "$here" && go build -trimpath -ldflags "-s -w" -o "$bin/sax-init" ./cmd/sax-init)
version=$(git -C "$root" describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)
(cd "$root/engine" && go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$bin/sax-engine" ./cmd/sax-engine)
(cd "$root/engine" && go build -trimpath -ldflags "-s -w" -o "$bin/containerd-shim-saxvm-v1" ./cmd/containerd-shim-saxvm-v1)
(cd "$root/engine" && go build -trimpath -ldflags "-s -w" -o "$bin/saxvm-agent" ./cmd/saxvm-agent)
# saxvm's Cloud Hypervisor, virtiofsd and kernel (build-assets.sh), if given
saxvm=
[ -z "${SAXVM_ASSETS:-}" ] || saxvm="--build-context saxvm=$(cd "$SAXVM_ASSETS" && pwd)"
name=sax-wsl-$arch.tar.gz
# (no pipe: sh has no pipefail, and a failed build must not leave a valid
# empty archive behind)
# shellcheck disable=SC2086 # $saxvm is empty or two words
docker buildx build --platform "linux/$arch" --target wsl --build-context "bin=$bin" $saxvm \
	--output "type=tar,dest=$bin/rootfs.tar" "$here/image"
gzip -9nc "$bin/rootfs.tar" >"$out/$name"
(cd "$out" && sha256sum "$name" >"$name.sha256")
ls -la "$out/$name"
