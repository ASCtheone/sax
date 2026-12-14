#!/bin/bash
# Build the guest root filesystem (image/Dockerfile) into out/image/ with
# BuildKit running in the spike VM itself (needs out/cm from the -cm setup).
# CI builds the same Dockerfile with: docker buildx build --output type=local,dest=out/image image
set -euo pipefail
# a relative SAXVM_ASSETS is from where the script was run
[ -z "${SAXVM_ASSETS:-}" ] || SAXVM_ASSETS=$(cd "$SAXVM_ASSETS" && pwd)
cd "$(dirname "$0")"
VM=$PWD
[ -x out/buildctl ] || { echo "missing out/buildctl (see README.md, -cm)"; exit 1; }
tmp=$(mktemp -d); trap 'exec 7>&- 2>/dev/null || true; rm -rf "$tmp"' EXIT
mkfifo "$tmp/in"
# Keep the VM up on a shell that reads the fifo; it exits when the fifo closes.
# BuildKit's data is on tmpfs in this VM: memory is its disk
./out/sax-machine -cm -image none -mem "${BUILD_MEM:-8192}" -- /bin/ss < "$tmp/in" > "$tmp/vm.log" 2>&1 &
vmpid=$!
exec 7>"$tmp/in"
for _ in $(seq 1 100); do [ -S out/buildkitd.sock ] && grep -q "booted" "$tmp/vm.log" && break; sleep 0.1; done
mkdir -p out/image
# saxvm's Cloud Hypervisor, virtiofsd and kernel (build-assets.sh arm64), if given
saxvm=()
[ -z "${SAXVM_ASSETS:-}" ] || saxvm=(--opt context:saxvm=local:saxvm --local "saxvm=$SAXVM_ASSETS")
./out/buildctl --addr "unix://$VM/out/buildkitd.sock" build --progress=plain \
  --frontend dockerfile.v0 --local context=image --local dockerfile=image ${saxvm[@]+"${saxvm[@]}"} \
  --output type=local,dest=out/image
echo exit >&7; exec 7>&-; wait $vmpid || true
(cd out/image && shasum -a 256 -c rootfs.erofs.sha256)
ls -la out/image
