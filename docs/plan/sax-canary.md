# Canary: one losable production stack on sax

**Goal (2026-12-24):** within a week, run one real compose stack (web + database) on a Linux server with the native sax engine, behind the owner's own reverse proxy, to learn how stable sax is under real use. The stack can be lost; the rest of production stays on proven tooling.

**Must-haves:**
1. **Survives reboots and crashes.** The engine starts on boot, containers come back under their restart policy, and a soak test proves it.
2. **Health checks and alerts.** A webhook alert when a container dies, turns unhealthy or loops, when the engine is down, or when the disk fills; an endpoint for an uptime checker.
3. **Volume backup and restore,** on a schedule, and tested by restoring.
4. **Zero-downtime updates,** for both the app (rolling update) and the engine (upgrade without dropping published ports).

## Work

| Piece | PR | State |
|---|---|---|
| Published ports survive engine restarts (systemd descriptor store) | this branch | done |
| Port takeover API (`POST /sax/containers/{id}/ports/takeover`) | this branch | done |
| `sax cmm up --rollout`: start-first rolling updates | stacked on #83 | done |
| Volume backup and restore, `sax cmm backup`, systemd timer | separate | |
| `sax cm monitor`: webhook alerts, `/health`, `/metrics` | separate | |
| Release ships the Linux engine tarball, deb and rpm | #82 | |
| Soak test on a Linux VM, then the runbook | last | |

## Published ports across engine restarts

Published ports are a userland proxy inside the engine (`engine/ports`). Containers already outlived the engine (their tasks are re-adopted, `containers/reconcile.go`), but their ports closed with it: until the new engine republished them, clients got "connection refused".

- **The descriptor store.** Under systemd (`NOTIFY_SOCKET` set, not rootless), the engine sends each listening socket to the unit's store (`sd_notify FDSTORE=1`, named `port-tcp-<ip>-<port>`, `engine/fdstore`) and removes it when the port is unpublished. systemd passes the sockets back to the next engine (`LISTEN_FDS`, `LISTEN_FDNAMES`); republishing a container's port takes its socket instead of binding a new one. Sockets nobody claims after the containers are re-adopted are closed and removed.
- **What a client sees during a restart:** the socket stays open, so the kernel completes the handshake and queues the connection until the next engine accepts it, about 2 s later (`RestartSec=2`). Connections already open through the old engine are closed: they are spliced inside it. A reverse proxy in front retries idempotent requests on a new connection.
- **The unit:** `NotifyAccess=main`, `FileDescriptorStoreMax=4096`, and `FileDescriptorStorePreserve=restart`, so `systemctl restart` and package upgrades keep the sockets too, not only crashes. That needs systemd 254 (Ubuntu 24.04, Debian 13, Fedora 39 and later); older systemd keeps them across crashes only. `systemctl stop` closes them, as it should.
- **A pitfall found by the tests:** `os.File.Fd()` puts the descriptor in blocking mode, and that flag is shared with the live listener, whose `Accept` and `Close` then hang. The store reads the descriptor through `SyscallConn().Control` instead.

## Port takeover

`POST /sax/containers/{id}/ports/takeover?from=OLD` (sax's own endpoint) moves OLD's published ports to `id`, both running: the listeners never close. New connections go to `id`'s address on the same container port; connections already open finish with OLD. `id` inherits OLD's port bindings, so it publishes them again on its next start; OLD loses them, so stopping it touches nothing. It refuses (409) when either container isn't running, OLD publishes nothing, `id` already publishes ports, or `id` has no network address.

## `sax cmm up --rollout`

`up --rollout [--rollout-timeout S] [--min-ready S]` updates the services whose configuration or image changed, one container at a time:

1. A new container `<name>-rollout` starts beside the running one, with the same configuration but no host ports (the old one holds them). On the project network it answers to the service name too.
2. It must become **healthy** (with a healthcheck) or keep **running for `--min-ready`** seconds (default 5, without one), within `--rollout-timeout` (default 120). If it exits, turns unhealthy or runs out of time, it is removed and the old container keeps serving; `up` fails.
3. It **takes over** the old container's published ports (`POST /sax/containers/{id}/ports/takeover`): new connections go to it, open ones finish with the old container.
4. The old container stops (its stop signal and grace period) and is removed; the new one is renamed to the old name.

**Stop-first instead** (the old container stops, then the new one starts), with the reason printed, when the service:
- sets `deploy.update_config.order: stop-first`;
- writes to a named volume or a bind mount: two copies of a database on one data directory would corrupt it. `order: start-first` overrides this for apps that can share their data;
- uses `network_mode` host, `service:` or `container:`, or another service joins its network;
- changes its published ports (they can't be handed over as they are).

A stopped container is recreated as without `--rollout`. A leftover `-rollout` container from an interrupted run is removed first.

**Tests:** `internal/cmm/rollout_test.go` (order of operations, failures keep the old container, stop-first cases, leftovers); `test-distro.sh` updates a health-checked web service with `--rollout` while a client asks it every 50 ms, and fails on any refused or failed request.
