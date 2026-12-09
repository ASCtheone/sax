# MicroVMs, Docker Sandboxes (`sbx`), and a microVM tier for sax

Research date: 2026-12-08. Sources are listed at the end. **[V]** marks a vendor claim with no published measurement. **[?]** marks something the sources don't settle.

---

## 1. What a microVM is

A microVM is a real hardware-virtualized VM (its own guest kernel, isolated by the CPU's VT-x or ARM EL2) with almost everything you don't need removed:

| | Classic VM (QEMU/VMware) | MicroVM | Container | gVisor |
|---|---|---|---|---|
| Isolation boundary | hypervisor | hypervisor | shared host kernel (namespaces, cgroups) | user-space kernel that intercepts syscalls |
| Device model | hundreds of emulated devices, BIOS/UEFI, PCI, USB, VGA | a handful of **virtio** devices (net, block, vsock, fs, balloon), serial console, no BIOS (direct kernel boot) | none | none |
| Boot | seconds to tens of seconds | **~100–200 ms** to guest `/sbin/init` | ~10–50 ms | ~50–150 ms |
| VMM memory overhead | 100+ MiB | **<5 MiB** (Firecracker) | ~0 | ~10–20 MiB |
| Runs its own kernel | yes | yes | no | emulated |
| Escape surface | large | small (Firecracker is about 50k lines of Rust) | the whole Linux syscall API | a smaller syscall API |

### The parts
1. **Hypervisor API**: the OS facility that runs guest code on the CPU. That's **KVM** on Linux (`/dev/kvm`), **Hypervisor.framework** on macOS (low level: vCPU and memory mapping only, no devices), **Virtualization.framework** on macOS (high level: Apple ships the devices, virtio-fs, NAT and vsock), and **Windows Hypervisor Platform (WHP)** on Windows.
2. **VMM (virtual machine monitor)**: a user-space process that owns guest memory, runs the vCPU threads, and emulates the virtio devices. Firecracker, Cloud Hypervisor, libkrun, QEMU microvm, and Docker's own VMM are all VMMs.
3. **Guest kernel**: a stripped Linux kernel built with only virtio drivers, booted directly (no bootloader). The VMM loads `vmlinux` into guest memory and jumps to it.
4. **Root filesystem**: a block image (ext4 or erofs), often read-only and shared, with a writable overlay on top. Some setups use virtio-fs.
5. **Guest agent / init**: PID 1 in the guest. It talks to the host over **vsock**, a socket type between host and guest that needs no network config, and it spawns processes, carries stdio/PTYs, and reports exit codes. Examples are Kata's `kata-agent`, Apple's `vminitd` (gRPC over vsock), and Firecracker users' own agents.
6. **Host-side services**: networking (TAP+bridge, or a user-mode network stack), file sharing, snapshots, and a jailer (chroot+seccomp+cgroups around the VMM itself).

### Reference implementations

| Project | Language | Hypervisor | Platforms | Notes |
|---|---|---|---|---|
| **Firecracker** (AWS) | Rust | KVM | Linux only | ~125 ms to `/sbin/init`, <5 MiB VMM memory. Devices: virtio-net/block/vsock/balloon, serial, i8042 (reset only). MMDS metadata service, rate limiters, jailer, snapshot/restore (full snapshots GA, diff snapshots in preview). REST API over a Unix socket. Powers Lambda and Fargate. No GPU, no virtio-fs. |
| **Cloud Hypervisor** | Rust (rust-vmm) | KVM, MSHV | Linux | Adds virtio-fs, VFIO/GPU, CPU and memory hotplug, live migration (v53 adds postcopy). Boot is a little slower and the attack surface larger. |
| **libkrun** (Red Hat/containers) | Rust, C ABI | KVM, **Hypervisor.framework** | Linux + macOS | Embeddable *library*: `krun_create_ctx`, configure, `krun_start_enter`. virtio-fs, vsock, **TSI (Transparent Socket Impersonation)**: the guest gets networking with **no virtual NIC**, because guest socket calls are proxied to host sockets. Powers krunvm, krunkit, crun's `krun` handler, Podman machine on macOS. No official Go bindings (third-party `go-microvm` exists). |
| **Apple Containerization** | Swift | Virtualization.framework | macOS 26+ only | One lightweight VM per container. `vminitd` (Swift, static) is PID 1 and serves gRPC over vsock. Optimized kernel, EXT4 block rootfs built from OCI layers. Used by Apple's `container` CLI. |
| **Kata Containers** | Go + Rust agent | QEMU / CH / Firecracker | Linux | An OCI/CRI runtime layered on a VMM, not a VMM itself. Uses `kata-agent` over vsock. |
| **gVisor** | Go | none (ptrace/KVM platform) | Linux | Not a VM. A user-space kernel. Cheaper, weaker boundary. |

---

## 2. Docker Sandboxes (`sbx`): how it works

### 2.1 Product shape
- A standalone CLI, `sbx`, plus a host daemon, **`sandboxd`**. It does **not** need Docker Desktop or Engine. It replaced the 2025 preview `docker sandbox`, which used containers inside Docker Desktop.
- **One microVM per sandbox (agent session).** The VM has its own Linux kernel and its own **private Docker Engine**, so `docker build` and `docker compose up` run inside the VM and the host socket is never mounted.
- Built-in agents: `sbx run claude | codex | copilot | cursor | gemini | kiro | opencode | droid | devin | docker-agent | shell`. Agents run unattended with `--dangerously-skip-permissions` (or Codex's bypass flag) **by default**, because the VM is meant to be the safety boundary.
- Versions: v0.37 in Aug 2026 (Arm guide), v0.53 on the product page, v0.54 around Nov 2026 (network proxies, mount policies, audit logging per one blog post **[?]**). Releases are published at `github.com/docker/sbx-releases`.
- Local use is free, including commercial use. Cloud mode (`--cloud`) is billed per second.

### 2.2 The VMM
- **Docker wrote its own VMM** (blog, Apr 16 2026). Their reason: "Firecracker … has no native support for macOS or Windows, full stop", and bolting cross-platform support onto a Linux-first VMM "means fighting abstractions". The result is "a single codebase for three platforms and zero translation layers."
- Hypervisor per OS: **macOS = Hypervisor.framework "called directly"**, **Windows = WHP "called directly"**, **Linux = KVM**. (The Arm guide says "Apple's virtualization framework". Docker's own pages say Hypervisor.framework, which means Docker writes its own devices like libkrun does, rather than using Apple's VZ devices.)
- The VMM's language isn't published **[?]**. The Rust rust-vmm stack is the likely candidate. Docker shipped a libkrun-based "Docker VMM" in Desktop before.
- Guest: **Ubuntu 26.04 LTS, aarch64, kernel 7.0.8** (Arm guide output on Apple silicon). The rootfs uses **erofs**, a compressed read-only image format (the K8s guide says the host kernel needs erofs).
- Disks: `DOCKER_SANDBOXES_ROOT_SIZE` defaults to 20 GB and `DOCKER_SANDBOXES_DOCKER_SIZE` (the inner engine's storage) to 10 GB. Each sandbox has its own image cache, so disk use grows.
- Resources: all host CPUs and 50% of host RAM by default, clamped to 512 MiB–32 GiB (second-hand, citing the `sbx run` reference). Override with `--cpus 2 --memory 4g`.
- Boot time: "near-instant" and "starts in seconds" **[V]**. No published number.
- Requirements: macOS 14+ on Apple silicon. Windows 11 with the HypervisorPlatform feature. Ubuntu 24.04+ with KVM, user in the `kvm` group. Nested virtualization is needed inside a VM.

### 2.3 Filesystem
- **Direct mount (default):** the host directory is shared over **virtio-fs**, read-write, at **the same absolute path** as on the host. Changes are instant with no sync step. The virtio-fs cache is on by default (`DOCKER_SANDBOXES_ENABLE_VIRTIOFS_CACHE=0` turns it off). Deletes propagate to the host.
- **Clone mode (`--clone`):** the repo is mounted read-only at `/run/sandbox/source` and the agent works on a private `git clone` inside the VM. The host gets a `sandbox-<name>` git remote to fetch from. `.env` and ignored files are still readable.
- **Mountless:** no host mount. Work lives in `/home/agent/workspace` inside the VM and survives stop/start.
- Rules: symlinks out of scope aren't followed. Hard links can escape. Docker warns that `.git/hooks`, `.github/workflows`, `.vscode/tasks.json` and `.claude/settings.json` can execute on the host later.
- A shared **skills store** is mounted read-only.

### 2.4 Network: everything goes through a host proxy
- Each VM has its own isolated network. VMs can't reach each other or the host directly.
- **All outbound TCP** goes to a proxy in `sandboxd` on the host:
  - **Forward HTTP/HTTPS proxy**: enforces policy and **injects credentials**.
  - **Transparent TCP proxy** for everything else: enforces policy, never injects.
- UDP is off by default (experimental opt-in). ICMP is always blocked. DNS goes through an internal resolver that answers only names an allow rule matches.
- **Policy presets:** `allow-all` (Open), `balanced` (default deny plus a baseline allowlist: AI APIs, package registries, OS repos, code hosts, container registries, cloud services, OCSP), and `deny-all` (Locked Down). Under balanced and deny-all, an unmatched request is **held and the user is asked to approve it**, not silently dropped.
- Rules match host, IP or CIDR and port. HTTP rules can also match method, path and query. `*` matches one label and `**` many. A deny anywhere beats an allow. Commands: `sbx policy allow network "myhost:22"`, `sbx policy ls`, `sbx policy log`.
- Upstream proxy chaining: HTTP, PAC or SOCKS5 (experimental).
- **SSH agent forwarding is on by default**. Keys stay on the host, but processes in the VM can request signatures.
- Port publishing goes through `sbx port`.

### 2.5 Credentials: never inside the VM
- Secrets live in the host keychain (macOS Keychain, Windows Credential Manager, Linux Secret Service, or a 0700 file on headless Linux).
- The VM sees only a **sentinel** (`proxy-managed`, `sbx-cs-<rand>`) in `ANTHROPIC_API_KEY` and similar. When the proxy sees an HTTPS request to a bound domain (for example `api.anthropic.com`), it **replaces the auth header** with the real value. That requires TLS termination at the proxy, which means a **MITM CA trusted inside the guest**. The docs imply this without stating it **[?]**.
- `sbx secret set anthropic|openai|github|… [--oauth] [--command 'gh auth token' --refresh 55m] [--ref op://…]`, plus `sbx secret set-custom --host --header`. OAuth sign-in runs on the host. Responses are masked best-effort.
- Bindings are stored in `~/.config/sbx/credentials.yaml`. Kits (YAML v3) can declare `proxyManaged` credentials.

### 2.6 Lifecycle and CLI
`create, run, exec, attach, ls, inspect, stop, rm, prune, reset, cp, port, policy, secret, settings, template, kit, skills, mcp, env (sbxenv.yaml), df, diagnose, daemon, login/logout, move (local↔cloud), schedule/ttl/volume (cloud), tui`.
- `stop` keeps the VM disk, so installed packages and images survive. `rm` deletes everything except host-mounted files. `sbx reset` wipes all state and secrets.
- Templates are Dockerfile-based (`sbx template save .`). **Kits** add tools, network rules and credentials, or define a whole agent image.
- Cloud sizes and prices: Micro 1 vCPU/2 GB $0.07/h, Small $0.14, Medium $0.28, Large $0.56, XL 16/32 $1.12. Paused sandboxes are free.

### 2.7 Weak points
- A direct mount gives the agent full write access to the real repo, including files that run later on the host.
- SSH agent forwarding is on by default.
- Running inside Kubernetes requires a privileged pod.
- No published performance numbers.
- Docker Hub login is required.

---

## 3. What sax already has that maps onto this

| sbx part | sax today |
|---|---|
| `sandboxd` host daemon with a socket API | **sax daemon** (`internal/server`, `ipc`), with per-session processes, persistent sessions, attach/detach, `--tail/--send`, MCP server |
| Attach to a PTY inside the sandbox | **Built in.** That is what sax does. |
| Per-sandbox isolated network, names, routes | **vnet** routers: virtual IPs, `.lan` names, first-match HTTP path routes, gateway, publishing, `sax net register` DNS |
| Host proxy enforcing policy | **vnet gateway** (`internal/vnet/gateway`: HTTP routing, DNS stub, publish). Needs egress policy and CONNECT/MITM added. |
| Declarative env (`sbxenv.yaml`, kits) | **`.sax.lan` / `~/.sax.net`** projects, apps, routes |
| Container-based dev sandbox | **`internal/cuc`** (the Claude Unleashed Container via Docker) and `sax_cuc_*` MCP tools |
| Static guest agent | **`ss-linux`**, a 3.1 MB static Go ELF, already proven running `FROM scratch` (`Dockerfile.scratch`) |

So sax already has the daemon, PTY multiplexing, attach, networking, routing and MCP control plane. **What's missing is the VMM layer, a guest image, the guest agent transport (vsock), and an egress/credential proxy.**

> Design tension: the vnet decisions in memory say "no Docker, no VM, no sudo". That holds for **vnet** (lightweight dev isolation). A microVM mode would be a separate **opt-in security tier** (`sax vm …`) for running untrusted agents, and vnet stays as it is. None of the options below need sudo: VZ needs only an entitlement, KVM needs membership in the `kvm` group, and WHP needs a Windows feature enabled.

---

## 4. How sax could replicate it

### 4.1 Target architecture

```
host                                               guest microVM (Linux, arm64/amd64)
┌───────────────────────────────┐                 ┌──────────────────────────────────┐
│ sax daemon                    │   vsock :1024   │ sax-init (PID 1, static Go)      │
│  ├─ session "agent1" (kind=vm)│◄───────────────►│  ├─ mounts, /dev, cgroups, net    │
│  │    tab/pane ↔ vm PTY stream │   (sax proto)   │  ├─ PTY spawn per sax pane        │
│  ├─ vmm backend (per OS)      │                 │  ├─ signals, resize, exit codes   │
│  │    vz | krun | firecracker │   virtio-fs     │  └─ optional dockerd              │
│  │    | whp/wsl                │◄──── /Users/x/p (same path) ───────────────────── │
│  ├─ egress proxy (vnet gw ++) │   vsock :1080   │ all TCP → vsock tunnel           │
│  │    policy, DNS, cred inject│◄───────────────►│  (gvisor-tap-vsock or TSI)       │
│  └─ MCP: sax_vm_* tools       │                 └──────────────────────────────────┘
└───────────────────────────────┘
```

Key idea: **the guest agent is sax itself.** Build `sax-init` as a static Linux binary (same as `ss-linux`), boot it as PID 1, and have the host daemon talk to it over vsock using sax's existing pane protocol. Every sax feature then works unchanged on VM sessions: tabs, splits, scrollback, `--tail`, `--send`, MCP, `<router>.<app>` addressing.

### 4.2 VMM backend per OS (Go, the sax language)

| OS | Recommended | Go route | Notes |
|---|---|---|---|
| **macOS (arm64)** | **Virtualization.framework** via `github.com/Code-Hex/vz/v3` | cgo/Obj-C, mature (used by Lima, Colima, vfkit) | Gives virtio-fs, vsock, NAT/file-handle network, Rosetta, and save/restore (macOS 14+) for free. Binary must be **codesigned with `com.apple.security.virtualization`** (ad-hoc signing works). Boots in ~0.5–1 s on Apple silicon (Lima/vfkit experience **[?]**, measure it). Hypervisor.framework/libkrun is what Docker does: more control, but it means owning a device model. Go with VZ first. |
| **Linux** | **Firecracker** (spawn the binary, `firecracker-go-sdk`) or **libkrun** (cgo) | Firecracker: proven, ~125 ms, snapshots. It lacks virtio-fs, so the workspace needs virtio-block, a 9p-like alternative, or **Cloud Hypervisor + virtiofsd** instead. libkrun: virtio-fs and TSI built in, one library for Linux+macOS. | Pick **libkrun on Linux** if one code path with virtio-fs matters, **Cloud Hypervisor** if you want snapshots plus virtio-fs. Needs `/dev/kvm` access (`kvm` group, no sudo). |
| **Windows** | **WSL2 utility VM** (cheap) or **WHP** directly (hard) | WSL: `wsl --import` a sax-built distro and run `sax-init` there. hcsshim (Go, Microsoft) can create HCS utility VMs. | Raw WHP means writing a VMM, as Docker did. Not worth it for v1. HCS via hcsshim is the realistic "real microVM" path. |

Abstraction:

```go
type Backend interface {
    Create(ctx context.Context, spec VMSpec) (VM, error) // kernel, rootfs, cpus, mem, mounts, vsock ports
}
type VM interface {
    Start(ctx context.Context) error
    DialVsock(port uint32) (net.Conn, error)
    Stop(ctx context.Context, graceful bool) error
    Snapshot(path string) error // optional, ErrUnsupported
    State() VMState
}
```

### 4.3 Guest image
- **Kernel:** a minimal config (virtio-{blk,net,vsock,fs,console,balloon}, overlayfs, erofs, cgroup v2, netfilter if docker-in-VM is wanted), around 8–15 MB, one each for arm64 and amd64. Build it in CI and ship it as a release asset that is downloaded on first `sax vm` use and verified with the existing update-signing key.
- **Rootfs:** two tiers.
  1. **Minimal:** erofs containing `sax-init` + busybox + CA certs (about 10 MB). Boots fastest.
  2. **Dev:** built from an **OCI image** (default Ubuntu or Debian, or the existing `ghcr.io/asctheone/cuc` image). Flatten the layers to ext4/erofs with go-containerregistry, then put a per-VM writable overlay on a sparse disk image. This replaces `cuc` with a VM-backed version.
- **sax-init duties:** mount proc/sys/dev/tmp, set up cgroups, configure `eth0` or the TSI shim, mount virtio-fs at the host path, set hostname and DNS (point at the host stub), drop to a non-root `agent` user with sudo, serve the vsock control API, reap zombies, and power off cleanly.

### 4.4 Workspace sharing
- virtio-fs tag `ws` mounted **at the same absolute path** as on the host, read-write by default. This is the sbx default and keeps tool paths and error messages identical.
- `--clone` mode: read-only mount plus a guest-side `git clone` and a host `git remote add sax-<vm>`. This is cheap to add.
- `--ro` and `--mount src:dst[:ro]` options.
- Phase 2 hardening: deny-list warnings for `.git/hooks`, `.claude/settings.json` and the other host-executed files, by diffing them on VM exit.

### 4.5 Network and egress policy (where vnet pays off)
- **Transport:** don't give the guest a NAT NIC. Route **all guest TCP over vsock to the host daemon**:
  - macOS/Linux option A: **`gvisor-tap-vsock`** (Go, used by Podman/CRC/Lima). It runs a user-mode TCP/IP stack in the host process, so every guest connection arrives as a Go `net.Conn` that the daemon can inspect. This fits sax best.
  - Option B: libkrun **TSI** (guest socket calls become host socket calls). Simpler, but tied to libkrun.
- **Policy engine:** reuse `vnet/rule.go` and its first-match semantics. Rules on host, CIDR, port, and HTTP method/path. Presets `open | balanced | locked`. **Hold-and-ask** for unmatched destinations via a sax status-bar prompt or an MCP notification. Log to `sax vm log`.
- **DNS:** the guest resolver points to the gateway DNS stub (`internal/vnet/gateway/dns.go` already exists) and answers only for allowed names. `.lan` names from vnet resolve too, so **VM apps can join vnet routers** and get gateway routes and `*.localhost` publishing for free.
- **Credential injection:** a host CA is generated per sax install and installed into the guest trust store. The proxy terminates TLS only for bound domains (`api.anthropic.com`, `api.github.com` and so on), swaps the sentinel header for the real secret (macOS Keychain / Windows Credential Manager / Secret Service, fitting the existing `secrets` patterns), then re-encrypts. All other TLS passes through untouched as CONNECT.
- **Ports in:** `sax vm port 3000` publishes through the existing vnet publish/gateway code.

### 4.6 sax UX
```
sax vm run claude .            # create + boot + attach, agent in a pane
sax vm create -n box1 --cpus 2 --mem 4g [--clone] [--image ghcr.io/asctheone/cuc] [path]
sax -a box1                    # sessions are just sax sessions (kind=vm)
sax vm exec box1 -- npm test
sax vm ls | stop | rm | prune | cp | port | policy | secret | log | snapshot
```
Add `sax_vm_*` MCP tools alongside `sax_cuc_*`. Let `.sax.lan` declare `runtime: vm` per app, so a `sax net up` project can mix host apps and VM apps.

### 4.7 Fast start (getting close to Firecracker numbers)
1. Minimal kernel, direct boot, no initrd, erofs rootfs: expect ~150–400 ms on KVM and ~0.5–1 s on VZ before any tuning **[?]**.
2. **Snapshot/restore** a pre-booted "warm" VM (Firecracker/CH snapshot, VZ `saveMachineStateTo`) to get **sub-100 ms** "starts" on Linux.
3. Optional pool of pre-booted idle VMs in the daemon.

---

## 5. Time estimate

Assumes one senior Go developer who knows the sax codebase, plus AI pair programming. "Days" are focused working days. The ranges include the testing pain usual for VMs (codesigning, kernel configs, CI with nested virtualization).

| # | Milestone | Scope | Estimate |
|---|---|---|---|
| 0 | **Spike** (like `spike/vnet`) | Code-Hex/vz boots a stock Linux kernel plus a busybox initramfs on the Mac, and a vsock echo works. Measure boot time. | **2–3 d** |
| 1 | **Guest image pipeline** | Kernel config and CI build (arm64+amd64), `sax-init` minimal PID 1, erofs/ext4 rootfs builder, signed release assets, first-run download and cache | **5–8 d** |
| 2 | **VM sessions on macOS** | `Backend` interface, VZ backend, sax pane protocol over vsock (PTY, resize, signals, exit), `kind=vm` sessions in session_manager, `sax vm create/run/ls/stop/rm/exec`, virtio-fs at the same path | **8–12 d** |
| 3 | **Networking v1** | gvisor-tap-vsock in the daemon, plain egress, DNS via the gateway stub, `sax vm port` via vnet publish | **5–7 d** |
| 4 | **Egress policy** | Reuse vnet rules, presets, hold-and-ask prompt in the status bar and over MCP, `sax vm log` | **5–7 d** |
| 5 | **Credential proxy** | Per-install CA, selective TLS termination, header swap, keychain stores on 3 OSes, `sax vm secret` | **6–10 d** |
| 6 | **Linux backend** | libkrun (cgo) or Cloud Hypervisor + virtiofsd, `/dev/kvm` checks, Ubuntu/Fedora testing | **6–10 d** |
| 7 | **OCI images** | Pull, flatten, overlay disk, `--image`, VM-backed `cuc` | **5–8 d** |
| 8 | **Docker in the VM** | Kernel netfilter/overlay config, dockerd in the dev image, data disk | **3–5 d** |
| 9 | **Clone mode + hardening** | `--clone`, host-exec file diff warnings, resource limits, cleanup, `prune/reset` | **4–6 d** |
| 10 | **Windows backend** | WSL2 distro path first (HCS/hcsshim later) | **6–12 d** |
| 11 | **Fast start** | Snapshot/restore, warm pool | **5–8 d** |
| 12 | MCP tools, `.sax.lan runtime: vm`, docs, release | | **3–5 d** |

**Totals**
- **MVP (macOS only, run an agent in a VM attached as a sax session, workspace mount, open network):** milestones 0–3, about **20–30 days (4–6 weeks)**.
- **sbx-equivalent on macOS + Linux (policy, credential injection, OCI images, docker-in-VM, clone mode):** milestones 0–9, about **53–83 days (3–4 months)**.
- **Full parity incl. Windows + fast start + polish:** about **67–108 days (4–5.5 months)**.

**Main risks (they drive the upper bounds):**
1. macOS codesigning and the VZ entitlement in the Homebrew and curl installers. The binary must be signed after the build, and the brew `--HEAD` source build loses the signature.
2. TLS MITM for credentials: certificate pinning in some CLIs, and Node/Python using their own CA bundles (set `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`).
3. CI: GitHub macOS runners don't allow nested virtualization, so VZ e2e tests need a self-hosted Mac. Linux runners do support KVM.
4. virtio-fs performance on `node_modules`-heavy repos. The cache defaults matter, and Docker turns the cache on.
5. The Windows path is the least certain: WSL2 is shared rather than per-VM isolated, and real per-VM isolation means HCS.

**Recommendation:** run milestone 0 (2–3 days) first. If VZ plus vsock plus a sax-init PTY feels fast on the Mac, commit to the macOS MVP (4–6 weeks). That alone gives you "Claude with `--dangerously-skip-permissions` inside a real VM, attached like any sax session", which is most of sbx's value. Add policy and credential injection next, because they are the security half of sbx. Leave Windows for last.

---

## 6. Open-source code to reuse

Checked on GitHub on 2026-12-08 for language, license and recent activity. All are usable from Go under permissive licenses unless noted.

| Repo | Lang / license | What it gives us | Where to look |
|---|---|---|---|
| [Code-Hex/vz](https://github.com/Code-Hex/vz) | Go, MIT | The macOS VM layer, **used as a library** in the spike | `example/linux` (the spike's starting point) |
| [crc-org/vfkit](https://github.com/crc-org/vfkit) | Go, Apache-2.0 | Small, readable command-line tool built on vz (used by Podman) | `pkg/config/virtio.go`, `pkg/vf/` |
| [lima-vm/lima](https://github.com/lima-vm/lima) | Go, Apache-2.0 | The most complete Go reference: VM backends, guest agent, port forwarding, user-mode networking, macOS signing in releases | `pkg/driver/vz/`, `cmd/lima-guestagent/`, `pkg/portfwd/`, `pkg/networks/usernet/` |
| [containers/gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock) | Go, Apache-2.0 | User-mode network over vsock, DNS, port forwarding. The milestone 3 transport, used as a library. | `pkg/virtualnetwork/`, `cmd/gvproxy/`, `cmd/vm/` |
| [e2b-dev/runtime](https://github.com/e2b-dev/runtime) (formerly e2b infra) | Go, Apache-2.0 | Open-source AI-agent sandboxes on Firecracker | `packages/envd` (guest daemon: processes, terminals, files), `packages/orchestrator` |
| [stacklok/go-microvm](https://github.com/stacklok/go-microvm) | Go, Apache-2.0 | Container images as microVMs on libkrun, including cgo bindings. Small project. | `docs/ARCHITECTURE.md`, `docs/NETWORKING.md`, `extract/` |
| [apple/containerization](https://github.com/apple/containerization) | Swift, Apache-2.0 | Guest kernel configs, `vminitd` design | `kernel/config-arm64`, `vminitd/` |
| [u-root/u-root](https://github.com/u-root/u-root) | Go, BSD-3 | Init and mount helpers | |
| [google/go-containerregistry](https://github.com/google/go-containerregistry) | Go, Apache-2.0 | Pull an image and flatten its layers | |
| [elazarl/goproxy](https://github.com/elazarl/goproxy) | Go, BSD-3 | TLS interception and CA generation for the credential proxy | |
| [anthropics/sandbox-runtime](https://github.com/anthropics/sandbox-runtime) | TS, Apache-2.0 | Network allowlists and ask-to-allow flow, without VMs | |
| [microsoft/hcsshim](https://github.com/microsoft/hcsshim) | Go, MIT | Hyper-V utility VMs and isolated containers on Windows | |
| [superradcompany/microsandbox](https://github.com/superradcompany/microsandbox), [kata-containers](https://github.com/kata-containers/kata-containers) | Rust, Apache-2.0 | References for the libkrun path and the guest-agent protocol | |

Notes:
- **Firecracker's Go projects are archived.** `firecracker-go-sdk` and `firecracker-containerd` were archived in Nov 2026. That points the Linux backend toward libkrun or Cloud Hypervisor.
- **arrakis is AGPL-3.0.** [abshkbh/arrakis](https://github.com/abshkbh/arrakis) is a Go AI sandbox on Cloud Hypervisor. Read it for ideas only and don't copy its code.
- **sax has no LICENSE file.** Reusing Apache/MIT code means keeping their notices, so pick a license.
- **Docker's sbx is closed source.** `docker/sbx-releases` only holds binaries.
- Reusing these cuts roughly 25–35% off the estimates: the macOS MVP becomes about 3–4 weeks, and sbx parity on macOS + Linux about 2–3 months.

## 7. Other guest operating systems (decided: out of scope, keep the microVM as is)

| Guest | On a Mac with Apple's framework | Elsewhere |
|---|---|---|
| macOS | Yes, Apple silicon only, installed from an **IPSW** (not an ISO). Full VM: about 10–30 s boot, 4–8 GB RAM, 30–60 GB disk. Apple's licence allows at most 2 at once. | n/a |
| Linux ISO, arm64 | Yes, with the framework's UEFI boot (macOS 13+) and the ISO attached as a USB drive | KVM: yes |
| Linux ISO, x86 | No. The framework only runs guests for the host CPU; Rosetta only runs x86 Linux programs inside ARM guests. | KVM: yes |
| Windows 11 ARM | Not in practice. Only a [hack](https://gist.github.com/wrmack/29d580a0bd665bace21609d5ef675ba1) (hidden setting plus a custom UEFI display driver) with no TPM or graphics. Use UTM (QEMU) or Parallels. | |
| **Windows Server Core (CLI)** | **No.** Microsoft releases no ARM64 Windows Server ([no plans as of Feb 2026](https://techcommunity.microsoft.com/discussions/windowsserverinsiders/is-there-a-plan-to-release-a-new-windows-server-on-arm-insider-preview/4545717)); x86 would need QEMU emulation. Windows' serial console also needs a classic serial port, which the framework doesn't provide. | **Linux + KVM:** x86 Server Core on QEMU or Cloud Hypervisor with virtio-win drivers, OpenSSH built in (about 1–2 weeks once the Linux backend exists; each VM needs a licence). **Windows host:** Hyper-V isolated `servercore`/`nanoserver` containers through hcsshim, the real Windows microVM equivalent (about 2–3 weeks, milestone 10). |

## 8. Spike results (milestone 0 done, plus extras)

The code is in `spike/vm/` (its own Go module, `saxvm`); see `spike/vm/README.md`. It was built from vz `example/linux`.

- **How it's built:**
  - **Host:** `saxvm`, using vz and ad-hoc signed with the virtualization entitlement.
  - **Guest:** `sax-init`, a static Go first process.
  - **Protocol:** a small framed vsock protocol.
  - **Initramfs:** written by a root-free builder.
  - **Kernel:** Kata 3.17.0's arm64 Linux 6.12.28, used unchanged. It already has virtio-fs, vsock, overlayfs, every cgroup v2 controller, all namespaces, seccomp, bridge/veth and legacy iptables NAT.
- **Results** (Apple silicon, macOS 27.0.1, 2 vCPU):

| What | Result |
|---|---|
| Boot, from VM config to `sax-init` ready over vsock (10 runs) | **median 178 ms** (164–195 ms). The research guessed 0.5–1 s. |
| Run one process over vsock, including exit code | 2 ms |
| Power off | ~11 ms |
| Host memory, idle VM (512 MiB) | about 65 MB (Apple's VM process) + 15 MB (`saxvm`) |
| Interactive terminal (size, `TERM`, colours, line editing) | ✓ |
| `-ws HOST[:GUEST][:ro]`, repeatable, over virtio-fs | ✓ read, write, read-only enforced |
| `-p [HOSTIP:]HOSTPORT[:GUESTPORT]` TCP forwarding over vsock; the VM needs no network card | ✓ 100 MB in 0.38 s (~275 MB/s), 20 parallel requests |
| `-net`: Apple NAT card, DHCP in `sax-init` | ✓ ~120–320 ms |
| `-docker`: official static Docker 29.10.1 shared at `/opt/docker`, `dockerd` started by `sax-init` | ✓ boot including engine ready ~330 ms |
| `docker run alpine` (pull + run) | ✓ ~8 s, mostly the pull |
| `docker build --network host` | ✓ (legacy builder) |
| nginx with `docker -p` chained to `saxvm -p`, `curl` from the Mac | ✓ |

- **Known gaps:**
  1. Containers on Docker's default bridge network have no internet: there's no `iptables` binary, so `dockerd` runs with `--iptables=false`.
  2. Images live in VM RAM and are lost on exit.
  3. No buildx or compose plugins.
  4. `ss` is a proof-of-concept shell: no `-c`, no redirection, no `&`.
  5. PID 1 doesn't reap orphaned processes.

  Gaps 1, 2 and 4 are best fixed together: an Alpine root filesystem with `switch_root` plus a data disk, about 2–3 days.
- **Technical lessons:**
  - The initramfs root can't `pivot_root`, so `dockerd` needs `DOCKER_RAMDISK=true`.
  - The guest clock is set from the Mac (`sax.time=`), so HTTPS pulls work.
  - Docker's binaries are shared read-only over virtio-fs rather than packed into the initrd.

---

## Sources
- Docker Sandboxes docs: https://docs.docker.com/ai/sandboxes/ · architecture: https://docs.docker.com/ai/sandboxes/architecture/ · isolation: https://docs.docker.com/ai/sandboxes/security/isolation/ · credentials: https://docs.docker.com/ai/sandboxes/configuration/credentials/ · install: https://docs.docker.com/ai/sandboxes/install/ · CLI: https://docs.docker.com/reference/cli/sbx/ · governance: https://docs.docker.com/ai/governance/local/
- Docker blog "Why MicroVMs" (2026-04-16): https://www.docker.com/blog/why-microvms-the-architecture-behind-docker-sandboxes/ · vs containers: https://www.docker.com/products/docker-sandboxes/vs-containers/ · product: https://www.docker.com/products/docker-sandboxes/
- Arm install guide (guest = Ubuntu 26.04, kernel 7.0.8): https://learn.arm.com/install-guides/sbx/
- K8s agent-sandbox sbx example (erofs, disk sizes): https://agent-sandbox.sigs.k8s.io/docs/use-cases/examples/docker-sbx/
- Third-party: https://lizard.build/blog/docker-sandboxes · https://www.rushis.com/docker-sandboxes-sbx-running-ai-coding-agents-in-fully-isolated-microvms/
- Firecracker design: https://github.com/firecracker-microvm/firecracker/blob/main/docs/design.md · study: https://arxiv.org/pdf/2005.12821
- libkrun: https://github.com/containers/libkrun · krunkit: https://docs.rs/crate/krunkit/1.2.0/source/README.md
- Apple Containerization: https://github.com/apple/containerization · Go VZ bindings: https://github.com/Code-Hex/vz
- MicroVM landscape: https://emirb.github.io/blog/microvm-2026/ · https://github.com/dakotac1994/awesome-microVM · https://www.pandastack.ai/blog/firecracker-vs-kata-vs-gvisor/
