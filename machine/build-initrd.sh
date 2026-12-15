#!/bin/bash
# Build the machine's initrd (sax-init, ss, sax-engine, saxvm's shim and
# agent, all linux/arm64) into OUTDIR/initrd.gz. It carries the engine,
# so it ships with each sax version.
#
# Usage: machine/build-initrd.sh [OUTDIR]   (default machine/out)
# VERSION and COMMIT (env) stamp the engine; default: git describe.
set -euo pipefail
cd "$(dirname "$0")"
REPO=$(cd .. && pwd)
OUT=${1:-out}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
VERSION=${VERSION:-$(cd "$REPO" && git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)}
COMMIT=${COMMIT:-$(cd "$REPO" && git rev-parse --short HEAD 2>/dev/null || echo "")}
export GOOS=linux GOARCH=arm64 CGO_ENABLED=0

go build -trimpath -ldflags='-s -w' -o "$OUT/sax-init" ./cmd/sax-init
(cd "$REPO" && go build -trimpath -ldflags='-s -w' -o "$OUT/ss" ./cmd/ss)
(cd "$REPO/engine" && go build -trimpath -ldflags="-s -w -X main.version=$VERSION -X main.commit=$COMMIT" \
  -o "$OUT/sax-engine" ./cmd/sax-engine)
# saxvm's shim and agent (sax-init copies them into the image's root)
(cd "$REPO/engine" && go build -trimpath -ldflags='-s -w' -o "$OUT/containerd-shim-saxvm-v1" ./cmd/containerd-shim-saxvm-v1)
(cd "$REPO/engine" && go build -trimpath -ldflags='-s -w' -o "$OUT/saxvm-agent" ./cmd/saxvm-agent)
unset GOOS GOARCH
go run ./mkinitrd -o "$OUT/initrd.gz" /init="$OUT/sax-init" /bin/sax-init="$OUT/sax-init" /bin/ss="$OUT/ss" \
  /bin/sax-engine="$OUT/sax-engine" /bin/containerd-shim-saxvm-v1="$OUT/containerd-shim-saxvm-v1" \
  /bin/saxvm-agent="$OUT/saxvm-agent" /etc/ssl/certs/ca-certificates.crt=/etc/ssl/cert.pem
