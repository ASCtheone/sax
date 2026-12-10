#!/bin/bash
# Build the container machine into out/: sax-init + ss (linux/arm64), initrd.gz,
# and the signed sax-machine host binary.
# Expects out/vmlinux (arm64 uncompressed Image; the Kata 3.17.0 kernel for now).
set -euo pipefail
cd "$(dirname "$0")"
REPO=$(cd .. && pwd)
mkdir -p out

[ -f out/vmlinux ] || { echo "missing out/vmlinux (see README.md)"; exit 1; }

GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o out/sax-init ./cmd/sax-init
(cd "$REPO" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o machine/out/ss ./cmd/ss)
ENGINE_VERSION=$(cd "$REPO" && git describe --tags --always --dirty 2>/dev/null || echo dev)
ENGINE_COMMIT=$(cd "$REPO" && git rev-parse --short HEAD 2>/dev/null || echo "")
(cd "$REPO/engine" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath \
  -ldflags="-s -w -X main.version=$ENGINE_VERSION -X main.commit=$ENGINE_COMMIT" -o ../machine/out/sax-engine ./cmd/sax-engine)
go run ./mkinitrd -o out/initrd.gz /init=out/sax-init /bin/sax-init=out/sax-init /bin/ss=out/ss \
  /bin/sax-engine=out/sax-engine /etc/ssl/certs/ca-certificates.crt=/etc/ssl/cert.pem

(cd "$REPO/engine" && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o ../machine/out/sax-build ./cmd/sax-build)
go build -o out/sax-machine ./cmd/sax-machine
codesign --force --entitlements vz.entitlements -s - out/sax-machine
rm -f out/saxvm   # old name

ls -la out/
