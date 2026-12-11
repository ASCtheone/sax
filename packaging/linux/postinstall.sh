#!/bin/sh
# After installing or upgrading the sax package: the sax group, then the
# services (when systemd runs; containerd is started, never restarted).
getent group sax >/dev/null || groupadd --system sax
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	systemctl enable --now containerd.service >/dev/null 2>&1 || true
	systemctl enable sax-buildkitd.service sax-engine.service >/dev/null 2>&1 || true
	systemctl restart sax-buildkitd.service sax-engine.service || true
fi
echo "sax engine: unix:///run/sax/engine.sock"
echo "to use it: sudo usermod -aG sax <user> (then log in again)."
echo "The sax group is equivalent to root on this host, like Docker's docker group."
