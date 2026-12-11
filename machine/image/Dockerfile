# syntax=docker/dockerfile:1
# sax container-machine guest root filesystem (roadmap 0.2).
# Output: rootfs.erofs (read-only root, lz4hc) + rootfs.erofs.sha256.
# Build with BuildKit (build-image.sh uses the spike VM; CI uses docker buildx):
#   buildctl build --frontend dockerfile.v0 --local context=image --local dockerfile=image --output type=local,dest=out/image
# Every download is pinned by version and sha256.

ARG ALPINE=alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

FROM ${ALPINE} AS fetch
RUN apk add --no-cache binutils
ARG CONTAINERD_VERSION=2.4.2
ARG RUNC_VERSION=1.5.3
ARG BUILDKIT_VERSION=0.35.1
ARG CNI_VERSION=1.10.0
ADD --checksum=sha256:37b84b9534533672528141b9d815f58621a2fe5deee2daa84317800255756689 \
    https://github.com/containerd/containerd/releases/download/v${CONTAINERD_VERSION}/containerd-static-${CONTAINERD_VERSION}-linux-arm64.tar.gz /dl/containerd.tgz
ADD --checksum=sha256:07b52aee923cc432c38fe4fb6809a08fc6471994efed650af3635350588a20be \
    https://github.com/opencontainers/runc/releases/download/v${RUNC_VERSION}/runc.arm64 /dl/runc
ADD --checksum=sha256:46c7d1799250bd8b31266ed718715ab9d3464bad0455d5bfbe48e2eeb92ca965 \
    https://github.com/moby/buildkit/releases/download/v${BUILDKIT_VERSION}/buildkit-v${BUILDKIT_VERSION}.linux-arm64.tar.gz /dl/buildkit.tgz
ADD --checksum=sha256:4f25d7f136be368746185fba6557d799cf3e1890f7556d450744ea20d300d68c \
    https://github.com/containernetworking/plugins/releases/download/v${CNI_VERSION}/cni-plugins-linux-arm64-v${CNI_VERSION}.tgz /dl/cni.tgz
RUN set -eux; \
    mkdir -p /out/usr/local/bin /out/usr/local/sbin /out/opt/cni/bin /x/containerd /x/buildkit /x/cni; \
    tar -xzf /dl/containerd.tgz -C /x/containerd; \
    install -m 0755 /x/containerd/bin/containerd /x/containerd/bin/containerd-shim-runc-v2 /x/containerd/bin/ctr /out/usr/local/bin/; \
    install -m 0755 /dl/runc /out/usr/local/sbin/runc; \
    tar -xzf /dl/buildkit.tgz -C /x/buildkit bin/buildkitd bin/buildctl; \
    install -m 0755 /x/buildkit/bin/buildkitd /x/buildkit/bin/buildctl /out/usr/local/bin/; \
    tar -xzf /dl/cni.tgz -C /x/cni; \
    for p in bridge host-local loopback portmap firewall tuning; do install -m 0755 /x/cni/$p /out/opt/cni/bin/; done; \
    # The image is musl (Alpine): every fetched binary must be static.
    for f in /out/usr/local/bin/* /out/usr/local/sbin/* /out/opt/cni/bin/*; do \
      if readelf -l "$f" | grep -q "Requesting program interpreter"; then echo "dynamic binary: $f"; exit 1; fi; \
    done

# Static QEMU user-mode emulators for foreign-architecture containers and
# builds (registered with binfmt_misc by sax-init; Rosetta takes x86-64
# when the Mac has it). tonistiigi/binfmt, the image docker uses for this.
FROM --platform=linux/arm64 tonistiigi/binfmt:qemu-v10.2.3@sha256:400a4873b838d1b89194d982c45e5fb3cda4593fbfd7e08a02e76b03b21166f0 AS qemu

FROM ${ALPINE} AS rootfs
# iptables-legacy: the guest kernel has xtables but no nf_tables.
RUN set -eux; \
    apk add --no-cache ca-certificates e2fsprogs iptables iptables-legacy ip6tables procps-ng; \
    legacy=$(command -v xtables-legacy-multi); dir=$(dirname "$legacy"); \
    for t in iptables ip6tables; do for s in "" -save -restore; do ln -sf xtables-legacy-multi "$dir/$t$s"; done; done; \
    iptables --version | grep -q legacy; \
    mkdir -p /var/lib/containerd /var/lib/buildkit /var/lib/sax /etc/containerd /etc/buildkit /etc/cni/net.d /run; \
    rm -rf /var/cache/apk/*
COPY --from=fetch /out/ /
COPY --from=qemu /usr/bin/qemu-x86_64 /usr/bin/qemu-i386 /usr/bin/qemu-arm /usr/bin/qemu-riscv64 \
    /usr/bin/qemu-ppc64le /usr/bin/qemu-s390x /usr/local/bin/
RUN set -eux; apk add --no-cache --virtual .chk binutils; \
    for f in /usr/local/bin/qemu-*; do \
      if readelf -l "$f" | grep -q "Requesting program interpreter"; then echo "dynamic binary: $f"; exit 1; fi; \
      readelf -h "$f" | grep -q "Machine:.*AArch64" || { echo "not arm64: $f"; exit 1; }; \
    done; \
    apk del .chk; rm -rf /var/cache/apk/*

FROM ${ALPINE} AS pack
RUN apk add --no-cache erofs-utils
COPY --from=rootfs / /rootfs
# --all-root: uid/gid 0 everywhere; -T0: fixed mtimes for reproducible output.
RUN set -eux; mkdir /out; \
    mkfs.erofs -zlz4hc --all-root -T0 /out/rootfs.erofs /rootfs; \
    cd /out && sha256sum rootfs.erofs > rootfs.erofs.sha256

FROM scratch
COPY --from=pack /out/ /
