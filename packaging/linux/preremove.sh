#!/bin/sh
# Before removing the sax-cm package (not on upgrade): stop the services.
# deb passes "remove"/"upgrade", rpm the number of versions left (0: removal).
case "${1:-}" in
remove | 0)
	if [ -d /run/systemd/system ]; then
		systemctl disable --now sax-monitor.service sax-engine.service sax-buildkitd.service >/dev/null 2>&1 || true
	fi
	if [ -e /etc/apparmor.d/sax-rootlesskit ]; then
		apparmor_parser -R /etc/apparmor.d/sax-rootlesskit >/dev/null 2>&1 || true
		rm -f /etc/apparmor.d/sax-rootlesskit
	fi
	;;
esac
