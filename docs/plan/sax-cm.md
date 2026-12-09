# Plan: `sax cm` / `sax cmm`, containers without Docker

Goal: build and run Dockerfiles and compose projects **without Docker**, with containerd driven directly from sax:

```
sax cm build -t app .                 # Dockerfile → image (BuildKit)
sax cm run -d -p 3000:3000 --name api app
sax cm ps | logs -f api | exec -it api sh | stop | rm | images | pull
sax cmm up -d --build                 # compose.yaml
sax cmm ps | logs -f | down -v
sax -a cm.api                         # a container is a sax session/tab, like net apps
```

Built on the microVM spike (`spike/vm`, PR #16) and the research in `docs/research/microvm-sbx.md`.

---

## 1. Architecture

```
Mac (sax, unsigned)                         container machine (microVM, Linux arm64)
┌─────────────────────────────────┐         ┌────────────────────────────────────────┐
│ sax cm / sax cmm (CLI)          │         │ sax-init (PID 1, then OCI hook)        │
│  ├─ containerd Go client ───────┼──unix──►│  containerd  ── runc                   │
│  ├─ BuildKit Go client ─────────┼──unix──►│  buildkitd (containerd worker)         │
│  ├─ compose-go (parse)          │ sockets │  CNI: bridge, portmap, firewall        │
│  └─ sax daemon: tabs, ports,    │  over   │  iptables-legacy, /etc/hosts per net   │
│     vnet gateway, MCP           │  vsock  │  data disk: /var/lib/{containerd,      │
│ sax-machine (signed helper) ────┼─────────┤             buildkit,cm-volumes}       │
│  owns the VZ VM, forwards ports │ virtio- │  $HOME shared at the same path          │
│  and sockets                    │   fs    │                                        │
└─────────────────────────────────┘         └────────────────────────────────────────┘
```

Decisions (my recommendations; each one changes the plan):
1. **One long-lived "container machine" VM**, named `default` by default, with `--machine <name>` for more. This is the Podman-machine / Docker Desktop model, not one VM per container. Boot is about 0.5 s, so the first `sax cm` command starts it automatically. The VM is the security boundary between your Mac and the containers.
2. **containerd and BuildKit run in the VM. sax holds the clients.** The containerd v2 Go client and the BuildKit Go client are compiled into `sax` and talk to the VM's sockets. That's "containerd handling built in", with no dockerd, nerdctl or docker CLI.
3. **A signed helper, `sax-machine`,** grown from the spike's `saxvm`, owns the VMs. It's the only binary that needs the `com.apple.security.virtualization` entitlement, so `sax` itself (Homebrew `--HEAD`, `go install`) never needs signing. It exposes the guest's containerd and BuildKit sockets as host Unix sockets in `~/.sax/machines/<name>/`, by extending the spike's vsock forwarding from TCP ports to Unix sockets.
4. **Networking (CNI and DNS) happens in the guest.** `sax-init` doubles as the OCI hook that runc calls when creating a container (the nerdctl approach): set up CNI and write `/etc/hosts`. sax on the Mac never touches network namespaces.
5. **Paths:** `$HOME` is shared at the same path, so `-v ./data:/data` and build contexts work unchanged. Named volumes and the image store live on the VM's data disk.
6. **Reuse instead of rewrite** (all Apache-2.0; keep the notices):
   - **Libraries:** `containerd/containerd/v2/client`, `moby/buildkit/client` with the `dockerfile.v0` frontend (runs inside buildkitd) and its progress UI, `compose-spec/compose-go/v2`, `containerd/go-cni` with the standard CNI plugins.
   - **Code to borrow:** nerdctl's `pkg/composer`, `pkg/ocihook`, `pkg/portutil`, `pkg/mountutil` and its flag semantics.

Out of scope: Windows/macOS guests, Kubernetes/CRI, Swarm, a Docker API socket. A Docker-compatible socket could come later.

## 2. Milestones

Each milestone gets its own branch, PR with a merge commit, and a tag `vX.Y.0` on main. CmdDo items in project `sax`, group `cm`. Code goes in `internal/<pkg>` with `cmd_cm_*.go` / `cmd_cmm_*.go` at the root, like `cmd_net_*.go`. TDD, 80% coverage, files under 800 lines.

| # | Branch | Scope | Done when | Effort |
|---|---|---|---|---|
| **S** | `spike/cm-clients` | **De-risk first.** In `spike/vm`: put containerd + buildkitd into the guest, forward their sockets to the Mac, and from a Mac Go program (1) pull and run alpine with the containerd client, (2) build a Dockerfile with the BuildKit client. | Both work from the Mac. Measure pull, run and build times. | 2–3 d |
| 1 | `feat/cm-guest-image` | Guest root filesystem: Alpine minirootfs + containerd + runc + buildkitd + CNI plugins + iptables-legacy + e2fsprogs. The initramfs `switch_root`s into it (which fixes `pivot_root` and the `ss` limits). ext4 data disk created on first boot. Built by a script in CI and shipped as a release asset with a sha256; the kernel stays pinned to Kata 3.17.0 for now. | Boot to containerd ready in under 1 s; images survive restarts. | 3–4 d |
| 2 | `feat/cm-machine` | `internal/machine` + the `sax-machine` helper (signed in the release workflow and installers): `sax cm machine start\|stop\|status\|rm\|ssh`, auto-start, idle stop, state in `~/.sax/machines/<name>/`, Unix-socket and TCP forwarding, `$HOME` share. | `sax cm machine start` gives containerd and BuildKit sockets on the Mac. Install scripts and Homebrew updated. | 4–6 d |
| 3 | `feat/cm-run` | `internal/cm` on the containerd client: `pull`, `images`, `rmi`, `run` (`-d -it --rm -e --env-file -p -v -w --name --entrypoint --user`), `ps`, `stop`, `start`, `rm`, `logs [-f]`, `exec [-it]`, `inspect`. Containers become sax sessions (`sax -a cm.<name>`). `-p` goes through machine port forwarding. Default network: CNI bridge with NAT, via the `sax-init` OCI hook. Namespace `sax`. | Day-to-day `run` flows match Docker. Unit tests for flag→OCI spec; integration tests against real containerd. | 6–9 d |
| 4 | `feat/cm-build` | `sax cm build` on the BuildKit client: `-t -f --build-arg --target --no-cache --platform linux/arm64`, context streamed from the Mac, `.dockerignore`, plain and TTY progress, output straight into containerd's image store, cache on the data disk. | Real projects (Node, Go, multi-stage) build. A rebuild with nothing changed uses the cache and finishes in under 2 s. | 3–5 d |
| 5 | `feat/cmm-compose` | `sax cmm` on compose-go: `up [-d] [--build]`, `down [-v]`, `ps`, `logs [-f]`, `build`, `exec`, `restart`, `pull`. Supports `services` (image/build/command/env/env_file/ports/volumes/working_dir/user), `depends_on` with `service_healthy`, `healthcheck`, named volumes, project network with service-name DNS (`/etc/hosts` from the hook), `restart` (unless-stopped handled by sax), and profiles. One view session per project, one tab per service, like `sax net up`. | Your Angular + Nest + Postgres compose stacks come up with `sax cmm up`. | 7–10 d |
| 6 | `feat/cm-integrations` | vnet gateway routes for compose services (`<svc>.<project>.localhost`, `.lan` names after `sax net register`), `sax_cm_*` / `sax_cmm_*` MCP tools, `runtime: cm` apps in `.sax.lan`, and status-bar ports. | Agents can drive `sax cm` over MCP; compose apps sit behind the gateway. | 3–5 d |
| 7 | later | Linux host: containerd directly or a KVM machine. Windows host: WSL machine. Docker API socket. | | |

**Totals:**
- **MVP**, building and running Dockerfiles on the Mac without Docker (S + 1–4): **18–27 days, about 4–5 weeks.**
- **Including compose:** add 7–10 days. **Including integrations:** add 3–5 days. The whole plan is **28–42 days, about 6–8 weeks.**

## 3. Working style

- **Spike the risky part (S) before building anything around it,** as with `spike/vnet` and `spike/vm`. If the containerd or BuildKit client over forwarded sockets is slow or awkward, change direction there, not in milestone 3.
- **Integration tests run against a real containerd without a VM.** The host-side code only needs a socket, so Linux CI (GitHub Actions ubuntu) runs containerd + buildkitd directly and tests `internal/cm` with `-race`. VM e2e tests run locally on the Mac (`//go:build vm`), because macOS runners can't nest virtualization.
- **One CmdDo item per milestone,** with sub-items for each command. Update them as work goes.
- **Release on every milestone:** branch → PR → merge commit → tag. Milestone 2 is the first one that changes installers and signing, so test `brew` and the curl installer there.
- **Keep the binary size in check:** the containerd and BuildKit clients add roughly 15–25 MB to `sax`. Track it per release and build-tag them out if needed.

## 4. Risks

| Risk | Mitigation |
|---|---|
| Signing and the entitlement in installers | Only `sax-machine` is signed. `sax` stays unsigned. |
| Bind-mount speed (virtio-fs) on `node_modules`-heavy repos | Virtio-fs cache on. Document a named volume for `node_modules`. Measure in S. |
| CNI hook complexity | Borrow nerdctl `pkg/ocihook`. Start with one bridge network, add per-project networks in milestone 5. |
| compose-go version drift | Pin it. Reject unsupported keys with a clear error rather than silently ignoring them. |
| Disk space (the Mac had 131 MB free) | Sparse data disk with a size cap, plus `sax cm machine df` and `sax cm system prune`. |
