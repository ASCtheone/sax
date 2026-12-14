#!/bin/sh
# sax-vm's postinstall and postremove: the engine finds the saxvm shim when
# it starts, so a running engine restarts to see it come or go. Containers
# keep running (they belong to containerd).
set -e
if [ -d /run/systemd/system ]; then
	systemctl try-restart sax-engine.service >/dev/null 2>&1 || true
fi
[ -e /dev/kvm ] || echo "sax-vm: /dev/kvm is missing: saxvm needs KVM (a kvm_intel or kvm_amd module)"
exit 0
