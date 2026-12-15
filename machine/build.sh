#!/bin/bash
# Build the container machine into out/: sax-init + ss (linux/arm64), initrd.gz,
# and the signed sax-machine host binary.
# Expects out/vmlinux (arm64 uncompressed Image: kernel/build.sh arm64 out).
set -euo pipefail
cd "$(dirname "$0")"
REPO=$(cd .. && pwd)
mkdir -p out

[ -f out/vmlinux ] || { echo "missing out/vmlinux (see README.md)"; exit 1; }

./build-initrd.sh out

(cd "$REPO/engine" && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o ../machine/out/sax-build ./cmd/sax-build)
go build -o out/sax-machine ./cmd/sax-machine
codesign --force --entitlements vz.entitlements -s - out/sax-machine
rm -f out/saxvm   # old name

ls -la out/
