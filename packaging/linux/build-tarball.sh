#!/bin/sh
# Builds sax-<version>-linux-<arch>.tar.gz: the sax core, the term, cm and
# k modules, sax-build, the engine, BuildKit and the CNI plugins it needs,
# the systemd units and install.sh; with --packages, also the deb and rpm
# packages sax (the core), sax-term, sax-cm (the module and the engine,
# its services enabled by the package scripts) and sax-k, installed in /usr.
# With SAXVM_ASSETS set to packaging/saxvm/build-assets.sh's output, the
# tarball also carries saxvm (vm/: its shim, agent, kernel, Cloud
# Hypervisor and virtiofsd), and --packages also makes the sax-vm packages.
#   [SAXVM_ASSETS=dir] packaging/linux/build-tarball.sh [--packages] [amd64|arm64] [outdir]
set -eu

packages=0
if [ "${1:-}" = --packages ]; then
	packages=1
	shift
fi
arch=${1:-amd64}
out=${2:-dist}
nfpm_version=2.49.1
root=$(cd "$(dirname "$0")/../.." && pwd)
cni_version=1.10.0
buildkit_version=0.35.1
rootlesskit_version=3.4.0
case $arch in
amd64)
	buildkit_sha=b248c2b91698aafef11818fe8b681dc5e341581f7d5676709ff45ca1f29b0408
	cni_sha=ce8603d6a1bd448efba5bd6dc44f38dce349f821aa57e1bb354b52628ebf1853
	rk_arch=x86_64 rk_sha=1a0a0f65c557f0a4af408e2843b9d6ffbef7a14b31b97e8a0d1c42a8339a736a ;;
arm64)
	buildkit_sha=46c7d1799250bd8b31266ed718715ab9d3464bad0455d5bfbe48e2eeb92ca965
	cni_sha=4f25d7f136be368746185fba6557d799cf3e1890f7556d450744ea20d300d68c
	rk_arch=aarch64 rk_sha=024c5ec14d5f90d1db5afc0498c0bad6aa7fa66d5a5b02d30608f6b01e448e4a ;;
*) echo "build-tarball.sh: unsupported arch $arch" >&2; exit 2 ;;
esac

version=$(git -C "$root" describe --tags --match 'v[0-9]*' --always --dirty)
commit=$(git -C "$root" rev-parse --short HEAD)
date=$(date -u +%Y-%m-%dT%H:%M:%SZ)
name=sax-$version-linux-$arch
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stage=$work/$name
mkdir -p "$stage/bin" "$stage/libexec/cni" "$out"
out=$(cd "$out" && pwd) # nfpm runs from the repo root

export GOOS=linux GOARCH=$arch CGO_ENABLED=0
ldflags="-s -w -X main.version=$version -X main.commit=$commit -X main.date=$date"
(cd "$root" && go build -trimpath -tags sax_core -ldflags "$ldflags" -o "$stage/bin/sax" .)
for m in term cm; do # the modules: found in ../libexec/sax from sax
	(cd "$root" && go build -trimpath -tags "sax_$m" -ldflags "$ldflags" -o "$stage/libexec/sax-$m" .)
done
# the k module is its own Go module (kube/)
(cd "$root/kube" && go build -trimpath -ldflags "$ldflags" -o "$stage/libexec/sax-k" ./cmd/sax-k)
(cd "$root/engine" && go build -trimpath -ldflags "-s -w" -o "$stage/bin/sax-build" ./cmd/sax-build)
(cd "$root/engine" && go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$stage/libexec/sax-engine" ./cmd/sax-engine)

bk=buildkit-v$buildkit_version.linux-$arch.tar.gz
curl -fsSL --retry 5 --retry-all-errors -o "$work/$bk" "https://github.com/moby/buildkit/releases/download/v$buildkit_version/$bk"
echo "$buildkit_sha  $work/$bk" | sha256sum -c - >/dev/null
tar -xzf "$work/$bk" -C "$work" bin/buildkitd
mv "$work/bin/buildkitd" "$stage/libexec/"

cni=cni-plugins-linux-$arch-v$cni_version.tgz
base=https://github.com/containernetworking/plugins/releases/download/v$cni_version
curl -fsSL --retry 5 --retry-all-errors -o "$work/$cni" "$base/$cni"
echo "$cni_sha  $work/$cni" | sha256sum -c - >/dev/null
tar -xzf "$work/$cni" -C "$stage/libexec/cni" ./bridge ./host-local ./loopback ./firewall

# rootless mode (sax-rootless.sh): rootlesskit
rk=rootlesskit-$rk_arch.tar.gz
curl -fsSL --retry 5 --retry-all-errors -o "$work/$rk" \
	"https://github.com/rootless-containers/rootlesskit/releases/download/v$rootlesskit_version/$rk"
echo "$rk_sha  $work/$rk" | sha256sum -c - >/dev/null
tar -xzf "$work/$rk" -C "$stage/libexec" rootlesskit

vm=${SAXVM_ASSETS:-}
if [ -n "$vm" ]; then
	for f in vmlinux vmlinux.config virtiofsd cloud-hypervisor VERSIONS; do
		[ -f "$vm/$f" ] || { echo "build-tarball.sh: $vm/$f missing (packaging/saxvm/build-assets.sh)" >&2; exit 1; }
	done
	grep -qx "arch $arch" "$vm/VERSIONS" || { echo "build-tarball.sh: $vm is not for $arch" >&2; exit 1; }
	mkdir -p "$stage/vm/bin" "$stage/vm/libexec"
	(cd "$root" && go build -trimpath -tags sax_vm -ldflags "$ldflags" -o "$stage/vm/libexec/sax-vm" .)
	(cd "$root/engine" && go build -trimpath -ldflags "-s -w" -o "$stage/vm/bin/containerd-shim-saxvm-v1" ./cmd/containerd-shim-saxvm-v1)
	(cd "$root/engine" && go build -trimpath -ldflags "-s -w" -o "$stage/vm/libexec/saxvm-agent" ./cmd/saxvm-agent)
	install -m 0755 "$vm/cloud-hypervisor" "$vm/virtiofsd" "$stage/vm/libexec/"
	install -m 0644 "$vm/vmlinux" "$stage/vm/libexec/"
	install -m 0644 "$vm/VERSIONS" "$vm/vmlinux.config" "$stage/vm/"
fi

here=$root/packaging/linux
cp "$here/sax-rootless.sh" "$stage/libexec/"
chmod 0755 "$stage/libexec/sax-rootless.sh"
cp "$here/install.sh" "$here/sax-engine.service" "$here/sax-buildkitd.service" "$here/sax-rootless.service" \
	"$here/sax-monitor.service" "$here/sax-alert@.service" "$here/sax-rootlesskit.apparmor" "$here/README.md" "$stage/"
chmod 0755 "$stage/install.sh"
tar -czf "$out/$name.tar.gz" -C "$work" "$name"
echo "$out/$name.tar.gz"

[ $packages = 1 ] || exit 0
# pkg_version: a release tag as is; a build after one sorts after it (and
# before the next): v1.13.1-97-gabc1234 -> 1.13.1+97.gabc1234
pkg_version() {
	v=${1#v}
	dirty=
	case $v in *-dirty) v=${v%-dirty}; dirty=.dirty ;; esac
	case $v in
	*-*-g*) base=${v%-*-g*}; rest=${v#"$base"-}; v="$base+${rest%%-*}.g${rest#*-g}$dirty" ;;
	*.*.*) [ -z "$dirty" ] || v="$v+dirty" ;;
	*) v="0.0.0+g$v$dirty" ;; # no tags: the commit
	esac
	echo "$v"
}
pkgdir=$work/pkg
mkdir -p "$pkgdir"
for u in sax-engine.service sax-buildkitd.service sax-rootless.service sax-monitor.service sax-alert@.service sax-rootlesskit.apparmor; do
	sed "s#@LIBEXEC@#/usr/libexec/sax#g" "$here/$u" >"$pkgdir/$u"
done
cp "$here/postinstall.sh" "$here/preremove.sh" "$here/postremove.sh" "$here/sax-k-server.service" "$here/sax-k-agent.service" "$pkgdir/"
# nfpm expands no variables in file paths: fill the template in
cp "$here/vm-postinstall.sh" "$pkgdir/"
configs="nfpm.yaml nfpm-term.yaml nfpm-cm.yaml nfpm-k.yaml"
[ -z "$vm" ] || configs="$configs nfpm-vm.yaml"
for c in $configs; do
	sed -e "s#\${STAGE}#$stage#g" -e "s#\${PKGDIR}#$pkgdir#g" \
		-e "s#\${ARCH}#$arch#g" -e "s#\${VERSION}#$(pkg_version "$version")#g" "$here/$c" >"$pkgdir/$c"
done
for c in $configs; do
	for p in deb rpm; do
		# nfpm may need a newer Go than ours; setup-go@v6 sets
		# GOTOOLCHAIN=local, which would refuse to fetch it
		(cd "$root" && GOOS= GOARCH= GOTOOLCHAIN=auto go run "github.com/goreleaser/nfpm/v2/cmd/nfpm@v$nfpm_version" package \
			-f "$pkgdir/$c" -p $p -t "$out/")
	done
done
