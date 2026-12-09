# VM spike: sax sessions in a Linux microVM (macOS, Virtualization.framework)

Milestone 0 of `docs/research/microvm-sbx.md`. Built from `Code-Hex/vz` `example/linux`.

## Layout
- `host/` is `saxvm`: boots the VM with vz (virtio console → `out/console.log`, entropy, vsock, virtio-fs), waits for the guest's hello, and runs processes over vsock. Ad-hoc signed with `com.apple.security.virtualization`.
- `init/` is `sax-init`: a static linux/arm64 PID 1. It mounts proc/sys/dev/devpts/tmp/run, mounts each `-ws HOST[:GUEST][:ro]` share (virtio-fs tags `ws0..N`, passed as `sax.mnt=ws0=/test,ws1=/data:ro` on the kernel cmdline; GUEST defaults to the host path), dials the host on vsock 1024 ("ready"), then serves one process per connection on vsock 1025, using a PTY or pipes.
- `proto/` is the frame protocol: `type u8 | len u32 | payload` (request, stdin, resize, output, exit, poweroff, error).
- `mkinitrd/` is a root-free newc cpio+gzip writer. The initrd holds `/init` (sax-init) and `/bin/ss` (the sax shell, linux/arm64).

## Kernel
`out/vmlinux` is the Kata Containers 3.17.0 arm64 kernel 6.12.28 (`vmlinux-6.12.28-153` from `kata-static-3.17.0-arm64.tar.xz`), the same fallback Apple's containerization uses. It has virtio-pci, vsock, virtio-fs and devtmpfs built in. `out/` is gitignored.

```
curl -LO https://github.com/kata-containers/kata-containers/releases/download/3.17.0/kata-static-3.17.0-arm64.tar.xz
tar -xJf kata-static-3.17.0-arm64.tar.xz ./opt/kata/share/kata-containers/vmlinux-6.12.28-153
cp opt/kata/share/kata-containers/vmlinux-6.12.28-153 out/vmlinux
```

## Run
```
./build.sh
printf 'pwd\nls\nexit\n' | ./out/saxvm -ws "$PWD" -- /bin/ss
./out/saxvm -ws "$PWD" -shell          # interactive PTY, $PWD at the same path
./out/saxvm -ws ./test:/test -shell    # ./test appears as /test in the VM
./out/saxvm -ws ./src:/src -ws ~/data:/data:ro -shell   # several mounts, read-only
./out/saxvm -ws ./www:/www -p 8080:80 -- /bin/sax-init serve 80 /www   # curl localhost:8080
./out/saxvm -ws "$PWD" -p 3000 -p 0.0.0.0:8443:443 -shell            # several ports, one on all interfaces
./out/saxvm -ws "$PWD" -bench 10 -- /bin/ss
```

### Ports
`-p [HOSTIP:]HOSTPORT[:GUESTPORT]` (repeatable) binds HOSTIP:HOSTPORT on the Mac (default `127.0.0.1`).
Each TCP connection opens a vsock stream to sax-init (port 1026), which dials `127.0.0.1:GUESTPORT`, then `[::1]`, inside the VM
and splices bytes both ways. The VM has no network card; sax-init only brings up `lo`. Forward errors go to `out/saxvm.log`.
TCP only. Measured: 100 MB in 0.38 s (~275 MB/s), 20 parallel requests OK. A guest port with nothing listening gives the client a reset.
`sax-init serve PORT DIR` is a built-in static file server for testing.

## Results (2026-12-08, Apple silicon, macOS 27.0.1, 2 vCPU / 512 MiB)
| What | Result |
|---|---|
| Boot (config → guest PID 1 ready over vsock), 10 runs | **median 178 ms** (164–195 ms) |
| Exec round-trip over vsock (new connection, spawn, exit code) | **2 ms** |
| Power off | **~11 ms** |
| Host memory, idle VM | VZ XPC process **65 MB** footprint + saxvm 15 MB |
| Initrd size | 2.3 MB (sax-init 2.5 MB + ss 3.0 MB, gzip) |
| virtio-fs at the same path | read ✓, write ✓ (mkdir visible on host) |
| PTY: size, TERM, colors, line editing, exit code | ✓ |

## Known gaps (fine for a spike)
- `ss` is a proof-of-concept shell: no `-c`, no redirection. A real image needs busybox or an OCI rootfs.
- No network device yet (that's milestone 3: gvisor-tap-vsock).
- PID 1 does not reap orphans (TODO in `init/main.go`).
- The guest clock isn't synced and there's no cgroups setup.

## Docker inside the VM (`-docker`)
`-docker` turns on `-net` (Apple NAT card, DHCP in sax-init), shares `out/docker` read-only at `/opt/docker`, defaults to 2 GiB RAM,
and sax-init starts `dockerd` before saying hello. The binaries are Docker's official static arm64 build (no kernel change needed: the Kata
kernel has overlayfs, cgroup v2 controllers, all namespaces, seccomp, bridge/veth and legacy iptables NAT).

```
mkdir -p out && curl -sSL https://download.docker.com/linux/static/stable/aarch64/docker-29.10.1.tgz | tar -xz -C out   # → out/docker/
./out/saxvm -docker -- /opt/docker/docker run --rm alpine echo hi
./out/saxvm -docker -ws ./app:/app -- /opt/docker/docker build --network host -t app /app
./out/saxvm -docker -p 8080:8080 -- /opt/docker/docker run --rm -p 8080:80 nginx:alpine     # curl localhost:8080 on the Mac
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
| `docker run -p 8080:80 nginx` + `saxvm -p 18080:8080`, curl from the Mac | ✓ |

Gaps: images live in guest RAM and vanish on exit (no data disk); bridge containers have no internet; no buildx/compose plugins.

## containerd + BuildKit without Docker (`-cm`, roadmap 0.1)
`-cm` turns on `-net`, shares `out/cm` read-only at `/opt/cm`, defaults to 2 GiB RAM, and sax-init starts **containerd**, then
**buildkitd** with its containerd worker (namespace `sax`, host network for `RUN`). Both sockets are forwarded to the Mac with the new
`-sock HOSTPATH:GUESTPATH` flag (`out/containerd.sock`, `out/buildkitd.sock`). `-sock` can forward any guest socket under `/run`, which the guest enforces too.

```
mkdir -p out/cm && for b in containerd containerd-shim-runc-v2 ctr runc; do ln -f out/docker/$b out/cm/$b; done
curl -sSL https://github.com/moby/buildkit/releases/download/v0.35.1/buildkit-v0.35.1.linux-arm64.tar.gz  | tar -xz -C out/cm --strip-components=1 bin/buildkitd
curl -sSL https://github.com/moby/buildkit/releases/download/v0.35.1/buildkit-v0.35.1.darwin-arm64.tar.gz | tar -xz -C out    --strip-components=1 bin/buildctl
./out/saxvm -cm -- /opt/cm/ctr -n sax version
./out/saxvm -cm -ws ./app:/app -- /bin/ss     # then, from another Mac terminal:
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
