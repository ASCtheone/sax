#!/bin/sh
# After removing the sax-cm package. State in /var/lib/sax is kept; delete it
# by hand to drop images, containers and volumes.
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
fi
