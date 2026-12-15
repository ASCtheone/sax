# sax container machine (macOS, Virtualization.framework)

This started as the VM spike (`spike/vm`, roadmap 0.1–0.2) and is now its own Go module, `github.com/asc/sax/machine`. It builds:
- **`sax-machine`:** the signed helper that owns the VM. It's the only sax binary that needs the `com.apple.security.virtualization` entitlement.
- **`sax-init`:** the guest agent (PID 1).

The main `sax` binary drives it with `sax cm machine ...` (`internal/machine`). `sax` doesn't link `vz` and stays unsigned.

## `sax cm machine` (roadmap 0.3)
```
machine/build.sh && machine/build-image.sh && machine/install-dev.sh   # assets → ~/.sax/machine (or $SAX_MACHINE_ASSETS)
sax cm machine start [name] [--cpus N] [--mem MiB] [--disk GiB] [--no-home]
sax cm machine status|stop|ls|df|rm [name]
sax cm machine ssh [name] [-- cmd...]     # login shell, or a command (exit code passed through)
```
- **State:** each machine lives in `~/.sax/machines/<name>/`:
  - `config.json`, `data.img` (sparse ext4), and the logs `daemon.log`, `machine.log` and `console.log`;
  - while it runs: `machine.json` (pid, boot time, sockets, shares), `agent.sock`, **`docker.sock`** (the sax engine's Docker API, see `engine/`), `containerd.sock` and `buildkitd.sock`.
- **Start:** `start` runs `sax-machine -cm -daemon -state DIR ...` detached in its own session, so the VM outlives `sax`, then waits for `machine.json`.
- **Stop:** SIGTERM, which powers the guest off cleanly. The helper is killed after 15 s.
- **ssh:** runs `sax-machine attach -state DIR`, which talks to sax-init's exec service through `agent.sock`.
- **Lookup:** `sax` finds the helper at `$SAX_MACHINE_BIN`, then in a package's `libexec/sax` (`<prefix>/bin/sax`, following a Homebrew or pkg link), then in the assets dir, then next to `sax`, then on PATH. The initrd comes from the package's `share/sax/machine`, else the assets dir. A package's files win because its initrd carries its own engine. The kernel and root filesystem come from the assets dir. When they are missing, `sax cm machine start` downloads them from the `guest-v*` release pinned in `internal/machine/guest_pin.go` (`machine/pin-guest.sh TAG`) and checks their sha256. A stamp file marks what sax downloaded, so a newer pin replaces only those, never the files `install-dev.sh` put there.

Measured (M-series, 4 vCPU / 4 GiB): `start` to ready in 0.8 s (VM boot 0.7 s, including containerd + buildkitd).

Releases sign `sax-machine` (Developer ID, hardened runtime) and ship it with the initrd in the Mac tarball, `.pkg` and Homebrew formula: see `packaging/macos/README.md`. `machine/build-initrd.sh` builds the initrd alone.

Not done yet:
- Auto-start from other `sax cm` commands, and idle stop.

## Layout (module)
- `cmd/sax-machine/` (was `host/`, binary `saxvm`): boots the VM with vz (virtio console → `out/console.log`, entropy, vsock, virtio-fs), waits for the guest's hello, and runs processes over vsock. Ad-hoc signed with `com.apple.security.virtualization`.
- `cmd/sax-init/`: a static linux/arm64 PID 1. It mounts proc/sys/dev/devpts/tmp/run, mounts each `-ws HOST[:GUEST][:ro]` share (virtio-fs tags `ws0..N`, passed as `sax.mnt=ws0=/test,ws1=/data:ro` on the kernel cmdline; GUEST defaults to the host path), dials the host on vsock 1024 ("ready"), then serves one process per connection on vsock 1025, using a PTY or pipes.
- `proto/` is the frame protocol: `type u8 | len u32 | payload` (request, stdin, resize, output, exit, poweroff, error).
- `mkinitrd/` is a root-free newc cpio+gzip writer. The initrd holds `/init` (sax-init) and `/bin/ss` (the sax shell, linux/arm64).

## Kernel
`out/vmlinux` is the machine's own arm64 kernel, built by `kernel/build.sh arm64 out` in Docker. It builds Linux 6.18.68 from the pinned source (`packaging/saxvm/pins.sh`) with `kernel/arm64.config`. That config is the Kata Containers 3.17.0 kernel's (which the machine used before), moved to 6.18 with `olddefconfig`, plus:
- **KVM**, so saxvm runs containers in VMs inside the machine (nested virtualization: an M3 or later, macOS 15 or later);
- **the legacy iptables tables**, which 6.17 made optional and the image's iptables-legacy needs;
- **tmpfs xattrs**: overlayfs on tmpfs needs them, and BuildKit runs on tmpfs in `build-image.sh`.

The build fails if `olddefconfig` would change the config. The guest-v* release publishes it as `vmlinux`.

```
machine/kernel/build.sh arm64 machine/out   # TMPDIR must be in a folder Docker's VM shares (macOS)
```

## saxvm in the machine
With nested virtualization (`sax-machine -nested`, on by default for `-cm` where the Mac supports it), `/dev/kvm` exists in the machine, and `docker run --isolation vm` runs the container in its own Cloud Hypervisor VM inside it:
- **Initrd:** the shim and agent ship in it next to the engine (`build.sh`), and sax-init copies them into the image's root.
- **Image:** Cloud Hypervisor, virtiofsd and the guest kernel ship in it, from `packaging/saxvm/build-assets.sh arm64`, given as `SAXVM_ASSETS=DIR ./build-image.sh` (the `saxvm` build context).

**Clock:** the guest's clock stands still while the Mac sleeps. The daemon checks every 30 s: when the Mac's wall clock has run ahead of its monotonic clock (it slept), and every 10 minutes, it sets the guest's clock with `sax-init settime` (a sync after sleep is retried until it works). A saxvm VM inside the machine keeps its own clock: a VM container that lives through a sleep has stale time until it restarts.

## Run
```
./build.sh
printf 'pwd\nls\nexit\n' | ./out/sax-machine -ws "$PWD" -- /bin/ss
./out/sax-machine -ws "$PWD" -shell          # interactive PTY, $PWD at the same path
./out/sax-machine -ws ./test:/test -shell    # ./test appears as /test in the VM
./out/sax-machine -ws ./src:/src -ws ~/data:/data:ro -shell   # several mounts, read-only
./out/sax-machine -ws ./www:/www -p 8080:80 -- /bin/sax-init serve 80 /www   # curl localhost:8080
./out/sax-machine -ws "$PWD" -p 3000 -p 0.0.0.0:8443:443 -shell            # several ports, one on all interfaces
./out/sax-machine -ws "$PWD" -bench 10 -- /bin/ss
```

### Ports
`-p [HOSTIP:]HOSTPORT[:GUESTPORT]` (repeatable) binds HOSTIP:HOSTPORT on the Mac (default `127.0.0.1`).
Each TCP connection opens a vsock stream to sax-init (port 1026), which dials `127.0.0.1:GUESTPORT`, then `[::1]`, inside the VM
and splices bytes both ways. The VM has no network card; sax-init only brings up `lo`. Forward errors go to `out/machine.log`.
TCP only. Measured: 100 MB in 0.38 s (~275 MB/s), 20 parallel requests OK. A guest port with nothing listening gives the client a reset.
`sax-init serve PORT DIR` is a built-in static file server for testing.

## Results (2026-12-08, Apple silicon, macOS 27.0.1, 2 vCPU / 512 MiB)
| What | Result |
|---|---|
| Boot (config → guest PID 1 ready over vsock), 10 runs | **median 178 ms** (164–195 ms) |
| Exec round-trip over vsock (new connection, spawn, exit code) | **2 ms** |
| Power off | **~11 ms** |
| Host memory, idle VM | VZ XPC process **65 MB** footprint + sax-machine 15 MB |
| Initrd size | 2.3 MB (sax-init 2.5 MB + ss 3.0 MB, gzip) |
| virtio-fs at the same path | read ✓, write ✓ (mkdir visible on host) |
| PTY: size, TERM, colors, line editing, exit code | ✓ |

## Known gaps (fine for a spike)
- `ss` is a proof-of-concept shell: no `-c`, no redirection. A real image needs busybox or an OCI rootfs.
- No network device yet (that's milestone 3: gvisor-tap-vsock).
- PID 1 does not reap orphans (TODO in `init/main.go`).
- No cgroups setup (spike).

## Docker inside the VM (`-docker`)
`-docker` turns on `-net` (Apple NAT card, DHCP in sax-init), shares `out/docker` read-only at `/opt/docker`, defaults to 2 GiB RAM,
and sax-init starts `dockerd` before saying hello. The binaries are Docker's official static arm64 build (no kernel change needed: the Kata
kernel has overlayfs, cgroup v2 controllers, all namespaces, seccomp, bridge/veth and legacy iptables NAT).

```
mkdir -p out && curl -sSL https://download.docker.com/linux/static/stable/aarch64/docker-29.10.1.tgz | tar -xz -C out   # → out/docker/
./out/sax-machine -docker -- /opt/docker/docker run --rm alpine echo hi
./out/sax-machine -docker -ws ./app:/app -- /opt/docker/docker build --network host -t app /app
./out/sax-machine -docker -p 8080:8080 -- /opt/docker/docker run --rm -p 8080:80 nginx:alpine     # curl localhost:8080 on the Mac
```

Guest setup for it: clock from `sax.time=` (TLS), `/etc/{hosts,passwd,group,resolv.conf}`, host CA bundle at
`/etc/ssl/certs/ca-certificates.crt`, cgroup2 at `/sys/fs/cgroup`, tmpfs `/var/lib/docker`. (Earlier this needed `DOCKER_RAMDISK=true`. The root is now a tmpfs; see `-cm` below.)
dockerd log: `/run/dockerd.log`.

Results (2026-12-09, Docker 29.10.1, containerd 2.4.2, runc 1.5.3):
| Test | Result |
|---|---|
| Boot incl. DHCP + dockerd ready | ~330 ms (DHCP ~120 ms, dockerd socket 51 ms) |
| `docker version` client+server | ✓ |
| `docker run alpine` (pull + run, bridge network) | ✓ ~8 s incl. pull |
| Container outbound, `--network host` | ✓ |
| Container outbound, default bridge | ✗ no NAT: dockerd runs `--iptables=false` (no iptables binary in the guest) |
| `docker build --network host` (RUN apk add) | ✓ legacy builder (buildx plugin not in the static tgz) |
| `docker run -p 8080:80 nginx` + `sax-machine -p 18080:8080`, curl from the Mac | ✓ |

Gaps: images live in guest RAM and vanish on exit (no data disk); bridge containers have no internet; no buildx/compose plugins.

## containerd + BuildKit without Docker (`-cm`, roadmap 0.1)
`-cm` turns on `-net`, shares `out/cm` read-only at `/opt/cm`, defaults to 2 GiB RAM, and sax-init starts **containerd**, then
**buildkitd** with its containerd worker (namespace `sax`, host network for `RUN`). Both sockets are forwarded to the Mac with the new
`-sock HOSTPATH:GUESTPATH` flag (`out/containerd.sock`, `out/buildkitd.sock`). `-sock` can forward any guest socket under `/run`, which the guest enforces too.

```
mkdir -p out/cm && for b in containerd containerd-shim-runc-v2 ctr runc; do ln -f out/docker/$b out/cm/$b; done
curl -sSL https://github.com/moby/buildkit/releases/download/v0.35.1/buildkit-v0.35.1.linux-arm64.tar.gz  | tar -xz -C out/cm --strip-components=1 bin/buildkitd
curl -sSL https://github.com/moby/buildkit/releases/download/v0.35.1/buildkit-v0.35.1.darwin-arm64.tar.gz | tar -xz -C out    --strip-components=1 bin/buildctl
./out/sax-machine -cm -- /opt/cm/ctr -n sax version
./out/sax-machine -cm -ws ./app:/app -- /bin/ss     # then, from another Mac terminal:
./out/buildctl --addr unix://$PWD/out/buildkitd.sock build --frontend dockerfile.v0 \
  --local context=./app --local dockerfile=./app --output type=image,name=docker.io/library/app:latest
```

**pivot_root fixed:** sax-init now copies the initramfs into a tmpfs, moves it to `/` and re-executes itself, so runc can `pivot_root`.
There's no `DOCKER_RAMDISK` and no `--no-pivot`. `-docker` still works.

Results (2026-12-09, containerd 2.4.2, runc 1.5.3, BuildKit 0.35.1, 2 vCPU / 2 GiB, Wi-Fi). The full driver run is in the PR description.
| Test | Result |
|---|---|
| Boot incl. root move, DHCP, containerd + buildkitd ready | 405–646 ms (containerd ~100 ms, buildkitd ~50 ms, DHCP ~120–290 ms) |
| `ctr images pull alpine:3.22` (4 MiB) | 3.9–12.5 s: network and registry time, which varies between runs |
| `ctr run --rm alpine echo` | ~0.15 s, including polling overhead |
| **`buildctl build` from the Mac** over the forwarded socket, multi-stage, `RUN apk add`, context streamed from the Mac | ✓ cold 7.5 s, **cached 0.2 s** |
| Built image is in containerd's store and runs with `ctr run` | ✓ |
| Bind mount (virtio-fs) vs container tmpfs: 200 MB write / read | 100 / 50 ms vs 20 / 10 ms |
| Bind mount vs tmpfs: create 5000 small files / stat walk / read all | **1030** / 20 / **480 ms** vs 30 / 0 / 10 ms (~35–50× slower) |

Findings:
- **The BuildKit client works from the Mac** through a vsock-forwarded Unix socket, including the session that streams the build context. So `sax cm build` can run on the host, or in the engine.
- **containerd's client must not run on the Mac.** Task stdio uses FIFOs that the *client* creates on its own filesystem and the shim opens, and logs and attach work the same way. A Mac-side containerd client can only manage images and metadata. That confirms the roadmap choice: **the engine runs in the guest, next to containerd**, and the Mac talks to the engine (Docker API) over a forwarded socket.
- **Small-file I/O on bind mounts is the main performance risk** (node_modules). Plan: named volumes or a volume cache for dependency directories, virtio-fs cache tuning, and measuring against Docker Desktop's VirtioFS in phase 1.

## Guest image + data disk (roadmap 0.2)
`image/Dockerfile` builds the container-machine root filesystem:
- Alpine 3.25 (pinned by digest), with ca-certificates, e2fsprogs and iptables-legacy (the kernel has xtables but no nf_tables).
- Static builds of containerd 2.4.2, runc 1.5.3, BuildKit 0.35.1 (buildkitd + buildctl) and CNI plugins 1.10.0 (bridge, host-local, loopback, portmap, firewall, tuning).

Every download is pinned by sha256, and the build fails on any dynamically linked binary. The output is `rootfs.erofs`, about 137 MB, compressed with lz4hc, all files owned by root, with fixed mtimes, plus a `.sha256` file.

```
./build-image.sh                  # BuildKit in the spike VM builds it → out/image/ (uses -cm -image none, so it needs out/cm)
./out/sax-machine -cm -- ctr -n sax images ls   # -cm now boots the image + out/data.img when out/image/rootfs.erofs exists
./out/sax-machine -cm -shell            # busybox sh in the image
```
CI (`.github/workflows/guest-image.yml`, ubuntu-24.04-arm) builds the same Dockerfile with `docker buildx` on PRs that touch it. A `guest-v*` tag publishes it as a release asset.

**Boot path.** The host passes the disks as virtio-blk devices and tells sax-init which is which on the kernel command line (`sax.root=vda sax.data=vdb`). Then:
1. sax-init in the initramfs mounts the erofs image read-only and puts a tmpfs overlay on top.
2. It copies itself to `/sbin/sax-init` in the overlay, makes the overlay the root (MS_MOVE + chroot) and re-executes itself.
3. It mounts the data disk at `/var/lib/sax` and bind-mounts `/var/lib/{containerd,buildkit,docker}` onto it.

`out/data.img` is a sparse raw file (64 GiB by default, `-data-size`). sax-init formats it ext4 on first boot when it has no ext4 superblock, and never touches an existing one. `-image none` skips the image.

Results (2026-12-09):
| Test | Result |
|---|---|
| Boot with image, data disk, DHCP, containerd + buildkitd ready | 297–535 ms (first boot includes `mkfs.ext4`, which takes about 0.1 s with lazy init) |
| Image built in one boot (`buildctl` from the Mac) is listed and runs in the next boot | ✓ |
| Data disk on the Mac after alpine + a build | 43 MB actually allocated (sparse) |
| Building the image itself in the VM | ✓ about 1 min cold. Needs `GODEBUG=http2client=0` for buildkitd: GitHub's CDN gives HTTP/2 `PROTOCOL_ERROR` through the VZ NAT. |
