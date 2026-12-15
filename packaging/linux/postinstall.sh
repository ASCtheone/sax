#!/bin/sh
# After installing or upgrading the sax-cm package: the sax group, then the
# services (when systemd runs; containerd is started, never restarted).
getent group sax >/dev/null || groupadd --system sax
# The rootless engine's AppArmor profile, where AppArmor restricts
# unprivileged user namespaces (its parser then knows the userns rule).
load_apparmor() { # load_apparmor PROFILE_FILE
	[ "$(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns 2>/dev/null)" = 1 ] &&
		command -v apparmor_parser >/dev/null || return 0
	install -m 0644 "$1" /etc/apparmor.d/sax-rootlesskit
	if ! apparmor_parser -r /etc/apparmor.d/sax-rootlesskit; then
		# an AppArmor without the userns rule would fail on it at every boot
		rm -f /etc/apparmor.d/sax-rootlesskit
		echo "could not load the AppArmor profile for rootlesskit: rootless mode may not start" >&2
	fi
}
load_apparmor /usr/share/sax/apparmor/sax-rootlesskit
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	systemctl enable --now containerd.service >/dev/null 2>&1 || true
	systemctl enable sax-buildkitd.service sax-engine.service >/dev/null 2>&1 || true
	systemctl restart sax-buildkitd.service sax-engine.service || true
fi
echo "sax engine: unix:///run/sax/engine.sock"
echo "to use it: sudo usermod -aG sax <user> (then log in again)."
echo "The sax group is equivalent to root on this host, like Docker's docker group."
echo "Without root, per user: systemctl --user enable --now sax-rootless"
