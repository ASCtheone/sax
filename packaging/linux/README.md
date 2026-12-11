# sax on Linux

On Linux, sax runs containers on the host itself, with no VM: the sax engine
(Docker API) and its BuildKit run as systemd services on the system
containerd. The default machine is that engine, so `sax cmm`, `sax cm build`
and `sax cm context` use it.

## Install from the tarball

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
- `/etc/systemd/system/sax-engine.service`, `sax-buildkitd.service`;
- state in `/var/lib/sax`, sockets in `/run/sax`.

**Uninstall:** `sudo ./install.sh --uninstall` (add `--purge` to delete
`/var/lib/sax`).

## Build the tarball

```
packaging/linux/build-tarball.sh amd64 dist   # or arm64
```
