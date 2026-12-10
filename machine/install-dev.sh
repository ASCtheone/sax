#!/bin/bash
# Install the locally built container-machine assets where `sax cm machine`
# looks for them: $SAX_MACHINE_ASSETS, else ~/.sax/machine.
# Run machine/build.sh and machine/build-image.sh first.
set -euo pipefail
cd "$(dirname "$0")"
dest=${SAX_MACHINE_ASSETS:-$HOME/.sax/machine}
mkdir -p "$dest"
for f in out/vmlinux out/initrd.gz out/image/rootfs.erofs out/sax-machine out/sax-build; do
  [ -f "$f" ] || { echo "missing $f (run build.sh and build-image.sh)"; exit 1; }
done
# cp -c clones on APFS (no extra disk use); fall back to a plain copy.
for f in out/vmlinux out/initrd.gz out/image/rootfs.erofs out/sax-machine out/sax-build; do
  cp -c "$f" "$dest/" 2>/dev/null || cp "$f" "$dest/"
done
# Copying keeps the ad-hoc signature, but re-sign to be safe.
codesign --force --entitlements vz.entitlements -s - "$dest/sax-machine"
ls -la "$dest"
