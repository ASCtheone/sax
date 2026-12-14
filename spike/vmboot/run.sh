#!/bin/sh
# Spike: time a microVM run of one command, sax-native (no Kata shim):
# virtiofsd + cloud-hypervisor with Kata's kernel and a Go init.
# Run as root on a KVM host from this directory, with KATA pointing at an
# extracted kata-static release (for cloud-hypervisor, virtiofsd, vmlinux).
#   KATA=/opt/kata ./run.sh [runs] [cmd,args]
set -eu
KATA=${KATA:-/opt/kata}
RUNS=${1:-7}
CMD=${2:-/bin/true}
OUT=$(pwd)/out
CLH=$KATA/bin/cloud-hypervisor
VFSD=$KATA/libexec/virtiofsd
KERNEL=$KATA/share/kata-containers/vmlinux.container
mkdir -p "$OUT/rootfs" "$OUT/ird"
[ -x "$OUT/rootfs/bin/true" ] || { echo "put a rootfs (e.g. alpine minirootfs) in $OUT/rootfs" >&2; exit 1; }
cp "$OUT/init" "$OUT/ird/init"
(cd "$OUT/ird" && find . | cpio -o -H newc --quiet) >"$OUT/initrd.cpio"
ms() { date +%s%3N; }
i=0
while [ "$i" -lt "$RUNS" ]; do
	i=$((i + 1))
	sock=$OUT/vfs.$i.sock
	rm -f "$sock"
	t0=$(ms)
	"$VFSD" --socket-path="$sock" --shared-dir="$OUT/rootfs" --cache=never --sandbox=none >/dev/null 2>&1 &
	while [ ! -S "$sock" ]; do sleep 0.001; done
	t1=$(ms)
	"$CLH" --kernel "$KERNEL" --initramfs "$OUT/initrd.cpio" \
		--cmdline "console=hvc0 quiet panic=-1 reboot=k i8042.noaux i8042.nomux i8042.nopnp i8042.dumbkbd sax.cmd=$CMD" \
		--cpus boot=1 --memory size=256M,shared=on \
		--fs tag=rootfs,socket="$sock" \
		--console tty --serial off >"$OUT/con.$i" 2>&1
	t2=$(ms)
	wait
	echo "run $i: total $((t2 - t0)) ms (virtiofsd $((t1 - t0)) ms, vm $((t2 - t1)) ms) | $(grep saxvm: "$OUT/con.$i" | tr '\n' ' ')"
done
