# syntax=docker/dockerfile:1
# sax container-machine guest root filesystem (roadmap 0.2).
# Output: rootfs.erofs (read-only root, lz4hc) + rootfs.erofs.sha256.
# Build with BuildKit (build-image.sh uses the spike VM; CI uses docker buildx):
#   buildctl build --frontend dockerfile.v0 --local context=image --local dockerfile=image --output type=local,dest=out/image
# Every download is pinned by version and sha256.

ARG ALPINE=alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
ARG TARGETARCH

# Downloads per architecture (TARGETARCH: arm64 for the Mac's VM, amd64
# for WSL on Windows), each pinned by sha256.
ARG CONTAINERD_VERSION=2.4.2
ARG RUNC_VERSION=1.5.3
ARG BUILDKIT_VERSION=0.35.1
ARG CNI_VERSION=1.10.0

FROM ${ALPINE} AS fetch-arm64
ARG CONTAINERD_VERSION
ARG RUNC_VERSION
ARG BUILDKIT_VERSION
ARG CNI_VERSION
ADD --checksum=sha256:37b84b9534533672528141b9d815f58621a2fe5deee2daa84317800255756689 \
    https://github.com/containerd/containerd/releases/download/v${CONTAINERD_VERSION}/containerd-static-${CONTAINERD_VERSION}-linux-arm64.tar.gz /dl/containerd.tgz
ADD --checksum=sha256:07b52aee923cc432c38fe4fb6809a08fc6471994efed650af3635350588a20be \
    https://github.com/opencontainers/runc/releases/download/v${RUNC_VERSION}/runc.arm64 /dl/runc
ADD --checksum=sha256:46c7d1799250bd8b31266ed718715ab9d3464bad0455d5bfbe48e2eeb92ca965 \
    https://github.com/moby/buildkit/releases/download/v${BUILDKIT_VERSION}/buildkit-v${BUILDKIT_VERSION}.linux-arm64.tar.gz /dl/buildkit.tgz
ADD --checksum=sha256:4f25d7f136be368746185fba6557d799cf3e1890f7556d450744ea20d300d68c \
    https://github.com/containernetworking/plugins/releases/download/v${CNI_VERSION}/cni-plugins-linux-arm64-v${CNI_VERSION}.tgz /dl/cni.tgz

FROM ${ALPINE} AS fetch-amd64
ARG CONTAINERD_VERSION
ARG RUNC_VERSION
ARG BUILDKIT_VERSION
ARG CNI_VERSION
ADD --checksum=sha256:da656542e754c699a0f438eab925e6ffdbd6346a4428e659f83dc058f04dcffe \
    https://github.com/containerd/containerd/releases/download/v${CONTAINERD_VERSION}/containerd-static-${CONTAINERD_VERSION}-linux-amd64.tar.gz /dl/containerd.tgz
ADD --checksum=sha256:50dcc0b257d724fe07f3852c2dda52340223f038227c7572644eec870741223e \
    https://github.com/opencontainers/runc/releases/download/v${RUNC_VERSION}/runc.amd64 /dl/runc
ADD --checksum=sha256:b248c2b91698aafef11818fe8b681dc5e341581f7d5676709ff45ca1f29b0408 \
    https://github.com/moby/buildkit/releases/download/v${BUILDKIT_VERSION}/buildkit-v${BUILDKIT_VERSION}.linux-amd64.tar.gz /dl/buildkit.tgz
ADD --checksum=sha256:ce8603d6a1bd448efba5bd6dc44f38dce349f821aa57e1bb354b52628ebf1853 \
    https://github.com/containernetworking/plugins/releases/download/v${CNI_VERSION}/cni-plugins-linux-amd64-v${CNI_VERSION}.tgz /dl/cni.tgz

FROM fetch-${TARGETARCH} AS fetch
RUN apk add --no-cache binutils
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
# builds (registered with binfmt_misc by sax-init; on the Mac, Rosetta
# takes x86-64 when it has it). tonistiigi/binfmt, the image docker uses
# for this; the image for the target holds the emulators for the others.
FROM tonistiigi/binfmt:qemu-v10.2.3@sha256:400a4873b838d1b89194d982c45e5fb3cda4593fbfd7e08a02e76b03b21166f0 AS qemu

# saxvm's Cloud Hypervisor, virtiofsd and guest kernel
# (packaging/saxvm/build-assets.sh), from a build context of that name:
#   --build-context saxvm=DIR (buildctl: --opt context:saxvm=local:saxvm --local saxvm=DIR)
# Without it this stage is empty and the image has no saxvm.
FROM scratch AS saxvm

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
ARG TARGETARCH
COPY --from=qemu /usr/bin/qemu-* /tmp/qemu/
# the emulators sax-init registers (binfmt.QEMUFor), static and built for
# this architecture
RUN set -eux; apk add --no-cache --virtual .chk binutils; \
    case "$TARGETARCH" in \
      arm64) want="x86_64 i386 arm riscv64 ppc64le s390x"; machine=AArch64 ;; \
      amd64) want="aarch64 arm riscv64 ppc64le s390x"; machine=X86-64 ;; \
      *) echo "unsupported $TARGETARCH"; exit 1 ;; \
    esac; \
    for a in $want; do \
      f=/usr/local/bin/qemu-$a; install -m 0755 /tmp/qemu/qemu-$a "$f"; \
      if readelf -l "$f" | grep -q "Requesting program interpreter"; then echo "dynamic binary: $f"; exit 1; fi; \
      readelf -h "$f" | grep -q "Machine:.*$machine" || { echo "not $TARGETARCH: $f"; exit 1; }; \
    done; \
    rm -rf /tmp/qemu; apk del .chk; rm -rf /var/cache/apk/*
# saxvm's shim (/usr/local/bin) finds these in ../libexec/sax; its shim and
# agent come with the engine (the Mac's initrd, the WSL distro's bin)
COPY --from=saxvm / /usr/local/libexec/sax/

FROM ${ALPINE} AS pack
RUN apk add --no-cache erofs-utils
COPY --from=rootfs / /rootfs
# --all-root: uid/gid 0 everywhere; -T0: fixed mtimes for reproducible output.
RUN set -eux; mkdir /out; \
    mkfs.erofs -zlz4hc --all-root -T0 /out/rootfs.erofs /rootfs; \
    cd /out && sha256sum rootfs.erofs > rootfs.erofs.sha256

FROM scratch AS erofs
COPY --from=pack /out/ /

# WSL 2 distro for Windows (sax cm machine on Windows): the same root, plus
# sax-init, sax-engine and saxvm's shim and agent from the bin build
# context, exported as a tar:
#   --target wsl --build-context bin=DIR --output type=tar
FROM rootfs AS wsl
COPY --from=bin sax-init sax-engine containerd-shim-saxvm-v1 /usr/local/bin/
COPY --from=bin saxvm-agent /usr/local/libexec/sax/
COPY wsl.conf /etc/wsl.conf

# the default target: the Mac VM's image
FROM erofs
