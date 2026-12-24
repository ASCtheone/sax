# sax on Linux

On Linux, sax runs containers on the host itself, with no VM: the sax engine
(Docker API) and its BuildKit run as systemd services on the system
containerd. The default machine is that engine, so `sax cmm`, `sax cm build`
and `sax cm context` use it.

## Packages

sax comes as four deb/rpm packages at the same version: `sax` (the core:
`sax`, `sxp`, `sxcm`, `sxvm`), `sax-term` (terminal sessions, dev servers,
`sax mcp`, `sax cmm`), `sax-cm` (the container engine and its services) and
`sax-vm` (saxvm, below). Install the core and the modules you use:

```
sudo apt install ./sax_*.deb ./sax-term_*.deb ./sax-cm_*.deb
sudo dnf install ./sax-[0-9]*.rpm ./sax-term-*.rpm ./sax-cm-*.rpm
```

The modules go in `/usr/libexec/sax`; update with the package manager
(`sax update` says so). `sxp -i` can still install a module per user, into
`~/.sax/modules`.

## Install from the tarball

The tarball installs everything at once: the core, the term and cm modules,
the engine, and saxvm when it carries `vm/`.

Needs systemd, containerd (`apt install containerd`, `dnf install containerd`
or `pacman -S containerd`) and iptables.

```
tar -xzf sax-<version>-linux-amd64.tar.gz
cd sax-<version>-linux-amd64
sudo ./install.sh                 # installs into /usr/local, starts the services
sudo usermod -aG sax $USER        # then log in again
```

The `sax` group is equivalent to root on this host, as Docker's `docker` group
is: its members can start privileged containers and mount any host path. Add
only users you would give sudo.

- `sax cm machine status`: whether the engine and BuildKit are running.
- `sax cm context`: make the docker CLI use the engine (or
  `DOCKER_HOST=unix:///run/sax/engine.sock`).
- `sax cmm up`: compose projects on the engine.

Docker can stay installed: sax keeps its own containerd namespace (`sax`),
bridge (`sax0`), networks that avoid the host's, and sockets under
`/run/sax`.

**Files:**
- `/usr/local/bin/sax`, `/usr/local/bin/sax-build`;
- `/usr/local/libexec/sax/`: `sax-engine`, `buildkitd`, `cni/` plugins;
- `/etc/systemd/system/sax-engine.service`, `sax-buildkitd.service`,
  `sax-monitor.service` (not enabled, below);
- state in `/var/lib/sax`, sockets in `/run/sax`.

**Uninstall:** `sudo ./install.sh --uninstall` (add `--purge` to delete
`/var/lib/sax`).

## Alerts and a health endpoint (sax-monitor)

`sax cm monitor` watches the engine from its own process and posts alerts
to webhooks: a container that exits non-zero (not after `docker stop`,
`kill` or `rm -f`), runs out of memory, turns unhealthy (and healthy
again) or restarts in a loop; the engine not answering for 30 s (and
back); under 10% or 5 GiB free on the filesystem of `/var/lib/sax`. One
alert per container and kind every 5 minutes; the rest are counted and
summarised.

The `sax-monitor` service runs it. It is installed but not enabled: write
the env file, then enable it.

```
sudo install -d /etc/sax
sudo install -m 0600 /dev/null /etc/sax/monitor.env
sudoedit /etc/sax/monitor.env
sudo sh -c 'set -a; . /etc/sax/monitor.env; sax cm monitor test'   # a test alert
sudo systemctl enable --now sax-monitor
journalctl -u sax-monitor
```

`/etc/sax/monitor.env` (every line optional; the file holds webhook
tokens, keep it `0600`):

```
# where alerts go: space- or comma-separated; FORMAT+URL sets one's format
SAX_MONITOR_WEBHOOK=https://hooks.example.com/services/REPLACE/ME
# json (default), slack (Slack, Mattermost, Discord's .../slack URL) or ntfy
SAX_MONITOR_FORMAT=slack
# only this compose project's containers (default: all)
#SAX_MONITOR_PROJECT=shop
# GET /health and /metrics; an empty value turns them off
#SAX_MONITOR_LISTEN=127.0.0.1:9419
#SAX_MONITOR_DOWN_AFTER=30s
#SAX_MONITOR_ROOT=/var/lib/sax
#SAX_MONITOR_DISK_MIN_PERCENT=10
#SAX_MONITOR_DISK_MIN_FREE=5GiB
#SAX_MONITOR_COOLDOWN=5m
#SAX_MONITOR_RESTART_COUNT=3
#SAX_MONITOR_RESTART_WINDOW=5m
```

Each has a flag of the same name (`--webhook`, `--format`, `--project`,
`--listen`, ...); `sax cm monitor --help` lists them.

- `GET http://127.0.0.1:9419/health`: 200 with JSON (engine, running,
  unhealthy and restarting containers, disk), or 503 when the engine is
  down, a watched container is unhealthy or the disk is low. Point an
  uptime checker at it (through a reverse proxy or tunnel: it has no TLS
  or auth, so keep it on loopback).
- `GET /metrics`: Prometheus text (`sax_engine_up`, `sax_containers{state}`,
  `sax_containers_unhealthy`, `sax_disk_free_bytes`,
  `sax_monitor_alerts_sent_total`, ...).
- Logs show a webhook's scheme and host only, never its path or query.
- The service runs as a dynamic user in the `sax` group (to reach the
  engine socket).

## Without root (rootless)

Each user can run their own engine, with no root and no `sax` group:
containerd, BuildKit and the engine run in a user namespace made by
rootlesskit (shipped in `libexec/sax`), with the user's subordinate IDs.

```
systemctl --user enable --now sax-rootless
export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/sax/engine.sock
export SAX_ENGINE_SOCK=$XDG_RUNTIME_DIR/sax/engine.sock         # sax cmm, sax cm
export SAX_BUILDKIT_SOCK=$XDG_RUNTIME_DIR/sax/buildkit/buildkitd.sock
sudo loginctl enable-linger $USER                               # optional: start at boot
```

- Needs `newuidmap`/`newgidmap` (`uidmap`, `shadow-utils` or `shadow`), the
  user in `/etc/subuid` and `/etc/subgid` (`useradd` does it), and `ip`.
- Networking: slirp4netns when installed (recommended), else rootlesskit's
  built-in gvisor-tap-vsock, under which containers can reach services on the
  host's `127.0.0.1`. pasta only with `SAX_ROOTLESS_NET=pasta`: it forwards
  every bound port on all addresses, so `-p 127.0.0.1:...` is not
  loopback-only there. Published ports are opened on the host
  as the user, so ports below 1024 need
  `sysctl net.ipv4.ip_unprivileged_port_start`.
- On hosts that restrict unprivileged user namespaces (Ubuntu 24.04 and
  later), the installers load an AppArmor profile, `sax-rootlesskit`, that
  lets sax's rootlesskit create one. Like Ubuntu's own profile for its
  rootlesskit, this lets any local user get a user namespace through that
  binary; remove `/etc/apparmor.d/sax-rootlesskit` (and
  `apparmor_parser -R` it) if no one on the host uses rootless mode.
- Removing the package leaves users' running `sax-rootless` units up until
  they stop them.
- State lives in `~/.local/share/sax`; stopping the unit stops the user's
  containers. Containers get no AppArmor profile (an unprivileged engine
  can't load one); seccomp applies as usual.

## Containers in their own VM (saxvm)

`docker run --isolation vm` (or `--runtime saxvm`) runs a container in its
own lightweight VM, with its own kernel, for code you don't trust. It needs
KVM (`/dev/kvm`: the `kvm_intel` or `kvm_amd` module) and runs on the
rootful engine.

- **Packages:** install `sax-vm` next to `sax-cm` (`apt install ./sax-vm_*.deb`,
  `dnf install ./sax-vm-*.rpm`). It restarts the engine, which then lists
  the `saxvm` runtime (`docker info`).
- **Tarball:** `install.sh` installs it when the tarball carries `vm/`.

It ships a guest kernel built for it (Linux 6.18 LTS), Cloud Hypervisor and
virtiofsd, in `libexec/sax`, with the shim `containerd-shim-saxvm-v1` in
`bin`. `/etc/sax/saxvm.json` overrides any of them and the VM's size:
`{"kernel": "...", "cpus": 2, "memory_mib": 512, "max_cpus": 8, "max_memory_mib": 8192}`.

## Build the tarball

```
packaging/linux/build-tarball.sh amd64 dist   # or arm64
```

With saxvm: build its kernel, virtiofsd and Cloud Hypervisor first (in
Docker; every source is pinned by version and checksum, the build images
by digest), then pass them in.
`--packages` makes the `sax`, `sax-term` and `sax-cm` debs and rpms, and
with saxvm the `sax-vm` ones too.

```
packaging/saxvm/build-assets.sh amd64 dist/saxvm-amd64
SAXVM_ASSETS=dist/saxvm-amd64 packaging/linux/build-tarball.sh --packages amd64 dist
```
