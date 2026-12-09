#!/bin/bash
# Build the VM spike into out/: sax-init + ss (linux/arm64), initrd.gz, signed saxvm host.
# Expects out/vmlinux (arm64 uncompressed Image; the spike uses the Kata 3.17.0 kernel).
set -euo pipefail
cd "$(dirname "$0")"
REPO=$(cd ../.. && pwd)
mkdir -p out

[ -f out/vmlinux ] || { echo "missing out/vmlinux (see README.md)"; exit 1; }

GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o out/sax-init ./init
(cd "$REPO" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o spike/vm/out/ss ./cmd/ss)
go run ./mkinitrd -o out/initrd.gz /init=out/sax-init /bin/sax-init=out/sax-init /bin/ss=out/ss /etc/ssl/certs/ca-certificates.crt=/etc/ssl/cert.pem

go build -o out/saxvm ./host
codesign --force --entitlements vz.entitlements -s - out/saxvm

ls -la out/
