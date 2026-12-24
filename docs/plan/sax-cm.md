# Roadmap: sax as a Docker / Podman replacement

**Goal:** people uninstall Docker Desktop or Podman and use sax instead, with no loss. Their scripts, IDEs, CI tools and compose files keep working. On top of that they get things only sax does.

```
sax cm build -t app .                  # Dockerfile → image (BuildKit)
sax cm run -d -p 3000:3000 --name api app
sax cm ps | logs -f api | exec -it api sh | stop | rm | images | pull | push
sax cmm up -d --build                  # compose.yaml
sax -a cm.api                          # a container is a sax session/tab
DOCKER_HOST=unix://$HOME/.sax/docker.sock docker compose up   # real docker tools keep working
```

**Decisions (2026-12-09):**

| # | Decision | Choice |
|---|---|---|
| 1 | Engine | **Our own Go engine on containerd** (+ runc/crun, BuildKit, CNI). Not dockerd, not Podman's stack. |
| 2 | Docker API | **A Docker-compatible socket is a first-class goal** (phase 3). It's what IDEs, Testcontainers, CI and `docker compose` talk to. |
| 3 | Platform order | **Mac first** (the sax machine VM already works: `spike/vm`, PR #16). Linux native next. Windows after that. |
| 4 | License | **Apache-2.0** (`LICENSE` at the repo root). Matches containerd, BuildKit, moby and nerdctl, so we can borrow their code and keep their notices in `NOTICE`. |

**Scope:** developer workstations and CI first. Swarm, Kubernetes orchestration and enterprise production are out of scope for now.

Background: `docs/research/microvm-sbx.md`, plus the spike in `spike/vm`, now `machine/` (178 ms boot, virtio-fs, ports, and Docker inside the VM, all proven).

---

## 1. Competitive landscape

| Product | Model | Strength | Gap sax targets |
|---|---|---|---|
| Docker Desktop / Engine | dockerd on containerd; one Linux VM on Mac/Windows | The standard; the whole ecosystem targets its API | Heavy, paid for larger companies, the Docker VM is a black box, sandboxes are a separate product (sbx) |
| Podman | Daemonless, rootless, conmon/crun/netavark, machine VM on Mac | Rootless, Quadlet/systemd, Docker API compat | Mac experience lags, compose through a shim |
| nerdctl / Finch | Docker-style CLI on containerd | Proven containerd mapping | CLI only, no Docker API, little UX |
| OrbStack | Closed source, very fast Mac VM | Speed, file sharing, `.orb.local` names | Mac only, closed, no agent features |
| Apple `container` | One VM per container (Virtualization.framework) | Strong isolation, native | No compose, no Docker API, young |
| Colima / Rancher Desktop | Lima VM wrapping dockerd or containerd | Free Docker Desktop alternative | Wrapper, nothing new |

## 2. What sax offers that they don't

1. **Containers as terminal sessions.** `sax -a cm.api` attaches, splits and scrolls back like any tab. A compose project gets one view, with one tab per service (like `sax net up`).
2. **vnet networking.** `<svc>.<project>.localhost` through the gateway, `.lan` names, first-match path routes and branch banners, all with no `/etc/hosts` edits and no sudo.
3. **Agent-native.**
   - Every action is an MCP tool.
   - `--isolation vm` runs any container in its own microVM (about 180 ms boot).
   - Agent sandboxes with sbx-style egress policy and credentials kept on the host.
4. **One tool** for terminal sessions, dev networking and containers. Today that means tmux, Docker Desktop, Traefik and ngrok together.

## 3. Architecture

```
front-ends:   sax cm / sax cmm (CLI)   Docker API socket (compat)   MCP tools
                     └──────────────┬───────────────┘
                     sax engine  (Go daemon, internal/engine)
     containers · images · networks+DNS · volumes · logs · health/restart · events · build · compose
                     │                       │                    │
                containerd ─ runc/crun    BuildKit             CNI plugins + sax-init OCI hook

Mac (phases 0–4):                                Linux (phase 5):
┌──────────────────────────┐ vsock ┌────────────────────────┐   engine + containerd run natively,
│ sax (unsigned): CLI, MCP,│──────►│ sax machine (VZ VM)    │   rootful or rootless
│ tabs, vnet, docker.sock  │       │ engine + containerd +  │
│ sax-machine (signed): VM,│virtio-│ BuildKit + CNI         │   Windows (phase 6): the same
│ port/socket forwarding   │  fs   │ $HOME at the same path │   machine on WSL2 or Hyper-V
└──────────────────────────┘       └────────────────────────┘
```

**Key choices:**

- **The engine is the product.** It owns the behaviour Docker users expect: networks with DNS, restart policies, health checks, logs, events, volumes, and compose. containerd only gives us containers, snapshots and images. One codebase serves every front-end.
- **On the Mac, the engine runs inside the VM, next to containerd.** The host `sax` is a thin client: CLI, tabs, vnet gateway, and the forwarded Docker socket. This is the same layout as Linux, where the engine runs directly on the host, so the code is identical and only the transport changes.
- **The engine API is a Docker-compatible HTTP API from day one.** The internal API *is* the Docker Engine API (a versioned subset that grows each phase), plus `/sax/*` extensions. The `sax cm` CLI uses it too, so every CLI feature is automatically API-compatible and phase 3 becomes "finish and certify" rather than "bolt on".
- **A signed helper, `sax-machine`,** owns the VMs. It's the only binary that needs the `com.apple.security.virtualization` entitlement, so `sax` stays unsigned (`brew --HEAD`, `go install`).
- **Networking happens in the guest.** CNI bridge, portmap and firewall plugins, set up from a `sax-init` OCI hook, the nerdctl approach. Service-name DNS comes from a small embedded DNS server per network, as Docker does with 127.0.0.11.
- **Paths:** `$HOME` is shared at the same path, so `-v ./data:/data` and build contexts work unchanged. The image store and named volumes live on the VM's ext4 data disk.
- **Reuse, all Apache-2.0, with notices recorded in `NOTICE`:**
  - **Libraries:** `containerd/containerd/v2/client`, `moby/buildkit` (client plus `dockerfile.v0`), `compose-spec/compose-go/v2`, `containerd/go-cni` and the standard CNI plugins, `moby/moby/api` types for the Docker API schema, and `docker/cli` for flag parsing and tests.
  - **Code to borrow:** nerdctl's `pkg/composer`, `pkg/ocihook`, `pkg/portutil`, `pkg/mountutil`, `pkg/healthcheck` and its flag semantics.

## 4. Roadmap

Each phase is a set of milestones. Each milestone gets a branch, a PR with a merge commit, and a tag `vX.Y.0` on main. CmdDo project `sax` has one item per milestone in groups `cm-p0` … `cm-p8`. Code goes in `internal/<pkg>`, with `cmd_cm_*.go` / `cmd_cmm_*.go` at the root. Each milestone needs TDD, 80% coverage and files under 800 lines.

### Phase 0: Foundations (Mac)

| # | Milestone | Done when |
|---|---|---|
| 0.1 | **Spike `spike/cm-engine`:** containerd + buildkitd in the spike guest, sockets forwarded to the Mac. From a Mac Go program, pull and run alpine with the containerd client and build a Dockerfile with the BuildKit client. Measure pull, run, build and bind-mount speed. | Both work. Numbers are in the research doc. Go or no-go on the design. |
| 0.2 | **Guest image:** Alpine minirootfs + containerd + runc + buildkitd + CNI + iptables + e2fsprogs. The initramfs `switch_root`s into it. ext4 data disk created on first boot. Built reproducibly in CI and shipped as a release asset with a sha256. Kernel pinned (Kata 6.12) and later our own config with nftables and TUN. | Boot to containerd ready in under 1 s. Images survive restarts. |
| 0.3 | **`internal/machine` + `sax-machine`:** `sax cm machine start\|stop\|status\|rm\|ssh\|df`, auto-start on the first `sax cm` command, idle stop, state in `~/.sax/machines/<name>/`, Unix-socket and TCP forwarding over vsock, `$HOME` share. Signing in the release workflow and installers. | `sax cm machine start` gives working sockets on the Mac. brew and curl installers are tested. |
| 0.4 | **Engine skeleton `internal/engine`:** a daemon in the guest serving `/_ping`, `/version` and `/info` on a Docker-API socket, plus an e2e harness (`//go:build vm`) and a Linux CI job that runs the engine on a real containerd without a VM. | `docker -H unix://… version` answers from sax. |

**0.1 result (2026-12-09): go.** containerd + buildkitd are ready about 150 ms after boot. `buildctl build` from the Mac works over a forwarded socket (cached rebuild in 0.2 s). The containerd client can't attach stdio from the Mac (FIFOs), which confirms the engine-in-guest design. Small-file I/O on bind mounts is 35–50× slower than tmpfs, so dependency-directory volumes are needed. Details are in `machine/README.md`.

**0.2 result (2026-12-09): done.** `machine/image/Dockerfile` produces a 137 MB erofs root (Alpine 3.25, static containerd, runc, BuildKit and CNI, iptables-legacy, all pinned by sha256). It boots read-only under a tmpfs overlay, with a sparse ext4 data disk formatted on first boot. containerd + buildkitd are ready in 0.3–0.5 s, and images survive restarts. CI builds it on `ubuntu-24.04-arm`, and a `guest-v*` tag publishes it. Our own kernel config (nftables, TUN) is still to do: 1.4 needs it.

**0.3 status (2026-12-09): lifecycle done, distribution pending.**
- The spike moved to its own module, `machine/`, which builds `sax-machine` (signed helper) and `sax-init`.
- `sax cm machine start|stop|status|ls|ssh|df|rm` (`internal/machine`) runs the helper detached with state in `~/.sax/machines/<name>/`. `start` is ready in 0.8 s.
- Still to do: signing in the release workflow, installers and Homebrew, downloading the released `guest-v*` assets, auto-start and idle stop.

**0.4 result (2026-12-09): done.**
- New module `engine/` (`sax-engine`): a Docker Engine API server (moby's own types, API 1.57, minimum 1.44) on containerd's v2 client.
- It runs in the machine after containerd and is forwarded to `~/.sax/machines/<name>/docker.sock`.
- **The real `docker` CLI (29.8) on the Mac gets answers to `docker version` and `docker info` from sax.**
- CI runs the engine on the runner's containerd and checks it with the docker CLI.

**1.1a result (2026-12-09): pull, list, inspect, tag, rmi done.**
- `docker pull` streams per-layer progress (fetched from containerd's active ingests). It also supports `--platform` and registry auth (X-Registry-Auth).
- `docker images` and `docker images --tree` show one entry per manifest list, with disk and content size for each platform. Their output matches dockerd's containerd image store.
- `docker rmi` follows dockerd's rules: removing by name untags, and removing by ID needs force when several names point at the image. An image in use is a conflict.
- Errors are classified as 404, 409 or 400 by `engine/errs`.

**1.1b result (2026-12-10): push, login, save/load, history, prune done. Milestone 1.1 is complete except multi-arch emulation.**
- `docker push`:
  - shows Preparing, Pushing (with bytes), Pushed, or Layer already exists, from containerd's push tracker;
  - ends with the digest line and aux;
  - pushes every tag when no tag is given;
  - pushes the whole index when all platforms are present, otherwise the best platform present.
- `docker login` checks credentials against the registry's `/v2/` auth challenge. The engine stores nothing: the CLI sends credentials with each request.
- `docker save` writes the best available platform manifest of each image, with a Docker `manifest.json`. Real dockerd loads these archives too (checked in CI). Trade-off: a loaded multi-platform image gets its platform manifest digest as its ID, not the index digest.
- `docker load` reads Docker and OCI archives and unpacks the best platform present. `docker history` and `docker image prune [-a]` work.
- Still open: ~~running other architectures~~ (done with 2.2, 2026-12-10), and ~~the `until`/`label` prune filters~~ (1.5d).

**1.2 result (2026-12-10): containers done for detached use.**
- New `engine/containers` package: a container manager with no dependency on containerd. It holds the records under `/var/lib/sax/engine/containers`, random names, dockerd's entrypoint/cmd/env/label merging, stop timeouts and signals, wait conditions, auto-remove, and a json-file log. After an engine restart it re-adopts running tasks through their FIFOs.
- `engine/containerd` provides the runtime: OCI spec options, overlayfs snapshots, runc tasks, delete with snapshot cleanup.
- Working with the real `docker` CLI: `run -d` (pulls a missing image automatically), `ps`, `ps -a` with filters, `logs` (stream choice, tail, timestamps, since/until), `stop`, `start`, `restart`, `kill -s`, `rename`, `wait`, `rm -f`, `run --rm`, `container prune`, `inspect`, `--network none`, `--privileged`, `--cap-add/--cap-drop`, `--read-only` and `--user`.
- Like dockerd, an image whose only local platform is foreign counts as "not found", so the CLI pulls the native variant; `--platform` picks one explicitly. Single-manifest images now report the platform from their config.
- For now containers share the machine's network: `bridge` behaves like `host` until 1.4.
- Rejected with a clear 400 rather than silently ignored: `-p`, `-v` and `--mount` volumes, restart policies, and other network modes.
- Next, 1.3: attach (foreground `docker run`, `-it`), `logs -f`, `exec`, resize.

**1.3 result (2026-12-10): container I/O done.**
- A per-container I/O hub sends raw stdout and stderr to every attached client.
  - It holds a stdin pipe that exists before start, because `docker run` attaches before it starts and piped input must wait rather than vanish.
  - With StdinOnce, stdin EOF closes the container's stdin (via CloseIO) while output keeps streaming until exit.
- The HTTP hijack session has its own context. net/http cancels the request context when a read on the hijacked connection hits EOF, and the CLI half-closes at once without `-i`. The session ends only on exit, on detach, or when a write to the client fails.
- Working with the real CLI:
  - foreground `docker run` with stdout and stderr kept separate and the exit code passed through;
  - piped `docker run -i`;
  - `docker run -it` and `docker exec -it` on a pty, with terminal size, TTY and exit code;
  - `docker attach` with Ctrl-P Ctrl-Q detach and custom `--detach-keys`;
  - `docker exec` (including `-i`, `-u`, `-w`, `-e`, `--privileged`, detached), with 126/127 for a failed exec;
  - `docker logs -f`, which ends when the container exits.
- Still open: attach over websocket (not used by the CLI); log rotation, including the `max-size` option.

**1.4a result (2026-12-10): networks done; `-p` follows in 1.4b.**
- `docker network create/ls/inspect/rm/prune/connect/disconnect`, with Docker's filters, its errors (403 for predefined networks and active endpoints) and the predefined `bridge`, `host` and `none` networks.
- Bridge networks run on CNI (bridge, host-local IPAM, firewall), with leases and the result cache on tmpfs so a reboot starts clean.
  - Each container gets a network namespace pinned at `/run/sax/netns/<id>`, created at every start and removed at exit. The stable path lets `container:<id>` be fixed at create time.
  - Subnets come from Docker's default pools (172.17–31/16, then 192.168/20s), skipping the host's own networks. `--subnet`, `--gateway`, `--ip-range`, `--ip`, `--internal` and the bridge name option are supported.
  - `network rm` deletes the bridge interface.
- An embedded DNS server listens on each user-defined network's gateway. It finds the asking container by its source address, resolves container names, aliases and short IDs across all of that container's networks, and forwards everything else to the host's resolvers (systemd-resolved's real ones on a stub host). As in Docker, the default bridge has no name resolution.
- Generated `/etc/hosts`, `resolv.conf` and `hostname` are bind-mounted into the container. `--network host`, `none` and `container:<id>` (which shares the target's hostname and files) work.
- Like Docker, an unknown network is an error at start, not at create, so the CLI does not try to pull the image first.
- Working with the real CLI: name and alias resolution, live connect and disconnect, egress through NAT, every network mode, and `docker compose up -d` (services find each other by name).
- Not yet:
  - attached `compose up`, which needs `/events` (done in 1.5b); `GET /volumes` answers an empty list until then;
  - isolation between different bridge networks (Docker's DOCKER-ISOLATION chains);
  - IPv6;
  - legacy `--link`;
  - a DNS name index (each lookup scans the container records, which is fine at compose scale).

**1.4b result (2026-12-10): published ports done.**
- `-p` (fixed ports, host ranges, `HOSTIP:`) and `-P` (every other exposed TCP port, on an ephemeral port in 32768–60999), with the image's `EXPOSE` merged into `Config.ExposedPorts`.
- `engine/ports` is a userland proxy, like docker-proxy: a listener on each host port inside the guest forwards to the container's primary address.
  - Either every port of a container is published or none is.
  - A taken port fails the start with Docker's error ("Bind for 0.0.0.0:N failed: port is already allocated"; the CLI exits 125).
  - Stop and kill unpublish and drop open connections, as stopping docker-proxy does. After an engine restart, running containers get the same host ports back; a port that is no longer free is dropped from the record and logged.
  - Connecting or disconnecting a running container moves its ports to its new primary address, or drops them when no network is left, so a released address is never served.
- The engine lists its published ports at `GET /sax/ports`; `?watch=1` streams a new list after every change. sax-machine follows that stream through the guest's engine socket and opens a matching listener on the Mac (`0.0.0.0` like Docker Desktop, or loopback), forwarding to the same port in the guest over vsock. Engine restarts keep the Mac listeners up.
- Shutdown first ends the long-lived streams (the port watch, `logs -f`, `wait`), so they no longer hold the engine for the 10 s shutdown timeout; a start or a pull in progress still finishes.
- The Mac retries a port it cannot bind (taken by a Mac process) every few seconds, and logs it once.
- `inspect` (`NetworkSettings.Ports`), `ps` (PORTS) and `docker port` match Docker. Host network mode drops the ports with Docker's warning; `container:` mode is refused with Docker's error.
- Working with the real CLI from the Mac: `-p`, `-P`, loopback ranges, conflicts, a freed port reused by another container, compose `ports:`, and an engine restart with a running container.
- Not yet:
  - UDP and SCTP ports (refused at create);
  - IPv6 host addresses;
  - binding a specific Mac address other than loopback or `0.0.0.0` (the Mac listens on it if it can; otherwise this is logged). In the guest such a port listens on all addresses, so `-p 10.0.0.1:8080:80` and `-p 10.0.0.2:8080:80` conflict, where Docker allows both;
  - preserving the client's source address (the proxy shows the gateway, as docker-proxy does);
  - sax-init does not reap orphans yet, so a restarted engine or an exited shim stays a zombie.


**1.5a result (2026-12-10): volumes done; events and restart policies followed in 1.5b.**
- `docker volume create/ls/inspect/rm/prune` (local driver) with Docker's filters (`name`, `label`, `dangling`, `driver`) and errors (409 for a volume any container mounts, `rm -f` ignores a missing one). Prune takes only anonymous volumes unless `all=true`, as API 1.42 and later do. Volumes live in `<root>/volumes/<name>/_data`.
- `-v`, `--mount` (bind, volume, tmpfs), `--tmpfs`, `--volumes-from` (with `:ro`), and the image's and the config's `VOLUME` as anonymous volumes.
  - Docker's rules: absolute destinations other than `/`, no duplicate mount points, `-v` creates a missing bind source while `--mount` refuses it, and the modes `ro`, `rw`, `nocopy` and propagation (`z`, `Z` and Desktop's consistency hints are accepted and ignored).
  - A named volume is created on first use. An empty volume gets the image's content at its mount point (copy-up, with owners and modes), read from the container's new snapshot. Paths resolve inside the rootfs, so an image symlink cannot reach the host.
  - Mounts are ordered parents first. A user mount at `/etc/hosts`, `resolv.conf` or `hostname` replaces the generated file.
  - `rm -v` and the engine's own `--rm` removal take the container's anonymous volumes (also those shared through `--volumes-from`) once no other container mounts them; named volumes stay. A failed create removes only the volumes it made that nobody else uses.
  - Copy-ups are serialised per volume, so containers created at once on a new volume copy into it once.
- Bind mounts from the Mac work under the shared home directory, which the machine mounts at the same path in the guest: `-v $PWD:/app` behaves as with Docker Desktop.
- `inspect` (`Mounts`, `Config.Volumes`) and `ps` show the mounts as Docker does.
- Working with the real CLI from the Mac: named and anonymous volumes, copy-up, read-write and read-only binds from the Mac, tmpfs, `--volumes-from`, rm in use, `rm -v`, prune with and without `-a`, and compose named volumes with `down -v`.
- Not yet:
  - volume driver options (`type`, `device`, `o`: NFS and tmpfs volumes) and volume subpaths;
  - non-recursive bind options;
  - Mac paths outside the shared home directory (they resolve in the guest);
  - `UsageData` sizes, which come with `system df` (1.5c).

**1.5b result (2026-12-10): events and restart policies done; health checks followed in 1.5c.**
- `GET /events` streams Docker's container, image, network and volume events with `since`, `until` and the `type`, `event`, `container`, `image`, `network`, `volume`, `label` and `scope` filters. The engine keeps the last 1024 events for `since`; a client too slow to keep up loses its stream rather than holding the engine back.
  - Containers: `create`, `start`, `attach`, `kill` (with the signal), `die` (with the exit code), `stop`, `restart`, `rename`, `destroy`, and `exec_create`/`exec_start`/`exec_die`. They carry the name, the image and the container's labels, so compose's project filter matches.
  - Images: `pull`, `push`, `tag`, `untag`, `delete`, `load`, `save`, `prune`. Networks: `create`, `connect`, `disconnect`, `destroy`. Volumes: `create`, `mount`, `unmount`, `destroy`, `prune`.
- Attached `docker compose up` works: it streams the logs, follows restarts and returns when the services end, with `--abort-on-container-exit` and `--exit-code-from`.
- Restart policies `no`, `on-failure[:N]`, `always` and `unless-stopped`, supervised by the engine, with Docker's validation (`--rm` conflicts, a retry count only with `on-failure`).
  - Docker's backoff: 100 ms, doubling up to a minute, back to 100 ms after a run of 10 s. `ps` and `inspect` show `Restarting`, and `RestartCount` counts the restarts.
  - `docker stop` and `kill` are manual stops: no restart follows, also for a container waiting out its backoff, which stops at once.
  - `docker start` and `restart` begin anew (count reset).
  - When the engine starts (an engine or machine restart): `always` containers start, even after a manual stop; `unless-stopped` ones start unless they were stopped by hand; a container whose task the restart killed follows its policy.
  - A container is restarting before its `die` event goes out, so compose sees the restart.
- Not yet:
  - health checks (1.5c);
  - `docker update --restart`;
  - a restarted container's first output can be missed by an attached `compose up`, which re-attaches on `start` (dockerd has the same race).

**1.5c result (2026-12-10): health checks done; `system df`/`prune` followed in 1.5d.**
- The image's `HEALTHCHECK` and `--health-*` (or compose `healthcheck:`) run in the container as dockerd runs them: `CMD` and `CMD-SHELL` (through the config's `Shell`, else `/bin/sh -c`), `NONE` disables. The container's settings override the image's field by field.
- dockerd's rules:
  - the defaults are a 30 s interval and timeout and 3 retries;
  - during the start period the probe runs every start interval and failures do not count;
  - `Retries` failures in a row make the container unhealthy and one success makes it healthy again;
  - a probe over its timeout fails with exit code -1;
  - output is kept to 4 KiB, and the last 5 results are kept.
- `inspect` shows `State.Health`, `ps` shows `(health: starting)`, `(healthy)` or `(unhealthy)` and filters on `health=`, and a status change publishes a `health_status: <status>` event. A stopped container reports unhealthy, as with dockerd; a start begins again at starting.
- Compose `depends_on: condition: service_healthy` works.
- Not yet:
  - probes do not publish `exec_*` events (dockerd does);
  - ~~`docker build` through the engine~~: done in 2.3.

**1.5d result (2026-12-10): `system df` and `system prune` done; milestone 1.5 is complete.**
- `docker system df` (and `-v`) reports images, containers, volumes and an empty build cache. It answers both the per-type form of API 1.52 and later and the legacy lists older clients read.
  - Images: the size counts each blob and unpacked layer once however many images share it (dockerd's `LayersSize`); images a container uses are active.
  - Each image has its shared size (what other images use too), so `-v` shows shared and unique sizes; reclaimable is the unique size of unused images, as the CLI computes it.
  - Containers: the size of each writable layer, reclaimable when stopped. Volumes: their sizes, reclaimable when no container mounts them.
- `docker system prune` (with `-a` and `--volumes`) works end to end.
  - Container prune reports the space it frees.
  - Container, network and image prune take `until` (a duration, Unix seconds or a timestamp), `label` and `label!`; volume prune takes `label`, `label!` and `all`.
  - `POST /build/prune` answers an empty report.
- Not yet:
  - the build cache: BuildKit runs beside the engine and its cache is not reported or pruned through it. A BuildKit build's leases in the engine's namespace count as image space;
  - `system df` does not count the size of container logs.

**2.1 result (2026-12-10): `sax cm build` done.**
- `sax cm build [--machine name] [flags] PATH` runs a Dockerfile build on the machine's BuildKit.
  - The `sax-build` helper ships with the machine assets. It sends the context from the Mac over BuildKit's session; the Dockerfile frontend applies `.dockerignore`, so ignored files never leave the Mac.
  - BuildKit's containerd worker writes the image, unpacked, into the engine's namespace, so `docker run` uses it at once with no load step.
  - Flags: `-t` (repeatable), `-f`, `--build-arg` (a bare name takes the value from the environment), `--label`, `--target`, `--no-cache`, `--pull`, `--progress auto|plain|tty|quiet|rawjson`, `--iidfile`, and `-q`, which prints only the image ID. Short flags group as pflag reads them (`-qt app`, `-tapp`).
  - Build check warnings are printed after the build, as docker prints them. Usage errors exit 125, as docker's do; flags planned for 2.2 (`--platform`, `--secret` and others) are refused by name.
  - Registry credentials come from the Mac's Docker config and credential helpers.
  - Ctrl-C, or SIGTERM to `sax`, cancels the running step at once; a second signal kills the build.
- An untagged build is kept as `moby-dangling@<digest>`, as dockerd names it, and lists as `<none>`. That name never counts as a repository: `rmi` of an image's last tag deletes the image, and a container created from an untagged build still blocks `rmi` after the image is tagged.
- `docker images` now takes filters: `dangling`, `reference` (globs on familiar names), `label`, `before`, `since` and `until`.
- Checked on the Mac: a Go multi-stage project (`--target`, `--build-arg`) and a Node project with `.dockerignore` build and run. A rebuild with nothing changed takes 0.7 s.
- Not yet:
  - a context from stdin or a URL (`-`, git, tarballs), and a Dockerfile from stdin (`-f -`);
  - rebuilding a tag leaves no `<none>` image for the old one: BuildKit moves the name and the old image is collected (dockerd keeps it as dangling);
  - the build cache is BuildKit's own: `system df` and `builder prune` do not see it (see 1.5d).

**2.3 result (2026-12-10): `docker build` and `docker buildx build` work against the sax socket.**
- The engine serves dockerd's builder endpoints from the machine's buildkitd (`sax-engine --buildkit`, set by sax-init).
  - `POST /grpc` answers `101` and serves BuildKit's control API over HTTP/2. Every call is relayed byte for byte, except `Solve`.
  - `POST /session` bridges the client's session (context upload, secrets, SSH, registry auth) onto BuildKit's `Control.Session` stream, with only the `X-Docker-Expose-Session-*` headers as metadata.
  - `/_ping` announces `Builder-Version: 2`.
- buildx picks its `docker` driver for the sax context on its own, because `/grpc` answers. It then exports with dockerd's `moby` exporter, which a standalone buildkitd lacks.
  - The engine rewrites that exporter in `Solve` into BuildKit's `image` exporter as dockerd's containerd store runs it: names normalised (`app` becomes `docker.io/library/app:latest`), unpacked, and untagged results named `moby-dangling@<digest>`.
- Checked with the Mac's docker CLI:
  - `docker build` (`-t`, `--build-arg`, `--target`, `-q`, a context from stdin, `--secret`, `--push`) and `docker buildx build --load`;
  - `docker compose build`, `docker buildx history ls` and `docker builder prune`;
  - Ctrl-C, which cancels the step in BuildKit;
  - a rebuild with nothing changed takes 1.1 s, including the CLI's start-up.
- buildkitd is set up as dockerd's builder is. It allows the `network.host` entitlement, so `--network host` works. It carries the worker label that gives `--add-host NAME:host-gateway` the guest's default gateway, which is the Mac.
- A build publishes image events, as dockerd's does: `tag` for each name, or `create` when untagged.
- `sax cm build` (2.1) stays as the path that does not need the Docker CLI.
- Not yet:
  - `docker system df` and `POST /build/prune` still report an empty build cache; `docker builder prune` and `docker buildx du` reach BuildKit's own;
  - multi-platform builds (2.2: QEMU or Rosetta in the guest).

**2.2 result (2026-12-10): multi-platform builds and runs.** Secrets, `--ssh`, `--output`, cache export and build contexts came with 2.3, through `docker build`.
- The arm64 guest runs other architectures' binaries through `binfmt_misc`. sax-init registers the emulators before containerd and buildkitd start.
  - **x86-64 uses Rosetta** when the Mac has it installed. sax-machine shares it as a virtio-fs device (`-rosetta`, on by default) and the guest mounts it at `/run/rosetta`.
  - **Without Rosetta, QEMU handles x86-64.** sax-machine says so and names the install command.
  - **i386, arm (v6/v7), riscv64, ppc64le and s390x always use QEMU.** QEMU 10.2.3 comes from `tonistiigi/binfmt`, pinned by digest in the guest image (+27 MB).
  - Entries use docker's flags: `CF`, plus `P` for QEMU, whose builds expect the program's own argv[0].
- BuildKit finds the emulators on start, and `docker buildx ls` lists the platforms.
  - `docker build --platform linux/amd64,linux/arm64 -t app .` stores one multi-platform image, and `docker run --platform` picks a variant.
  - An emulated amd64 `go build` takes 7.8 s, against 1.5 s native.
- `docker run --platform` works for amd64, arm/v7, 386, riscv64, ppc64le and s390x.
- Fixed in the engine: `docker image prune` (without `-a`) removed images pulled by digest. Like dockerd, it now takes only images with no name at all.
- Fixed in the engine: run, inspect, history, save and push take the best platform match, not the first. On arm64 the matcher also accepts arm/v7, which needs an emulator, and on amd64 it also accepts 386.
- Not yet:
  - `sax cm machine start` has no switch to turn Rosetta off; `sax-machine -rosetta=false` does it.
  - The kernel checks the newest binfmt entry first. So `docker run --privileged tonistiigi/binfmt --install amd64` in the machine adds a QEMU x86-64 entry that wins over Rosetta until the next boot.
  - Found along the way: `docker export`, and `docker cp` from a container that is not running, are not implemented (1.3 gaps).

**3.1 coverage (2026-12-11).** Each of the 108 operations in the Engine API 1.57 spec (moby `api/swagger.yaml`) was probed against the engine.
- Swarm, services, nodes, tasks, secrets, configs and plugins are out of scope: 41 operations.
- Not served yet: container `stats`, `changes`, `export`, `update` and `archive` (GET and PUT, which `docker cp` uses), `commit`, image `search` and `attestations`, `distribution/{name}/json`, and volume update.
- The order: 3.1a top and pause (done), 3.1b stats, 3.1c cp and export, 3.1d commit, diff and update.

**3.1a result (2026-12-11): `docker top`, `pause` and `unpause` done.**
- `top` runs `ps` in the machine, as dockerd runs it on its host: `-ef` by default, or the client's ps options, with the rows filtered to the container's processes. The guest image now has procps-ng (+1 MB), because BusyBox `ps` ignores options.
- `pause` and `unpause` use the cgroup freezer.
  - A paused container shows `Up … (Paused)`, `State.Paused`, and the `status=paused` filter, and it is listed by `docker ps`.
  - Exec and attach are refused while paused, and so is `rm` without `-f`. Pausing again, unpausing a running container, or pausing one that is not running gives dockerd's 409s. Pause and unpause emit their events.
  - Like dockerd, `stop` and `kill` with the stop signal thaw the container right after the signal, so it exits gracefully. SIGKILL thaws it too. Health checks are skipped while paused.
  - A paused container stays paused across an engine restart.
- Checked with the docker CLI and `docker compose top/pause/unpause`.
- Not yet: if the engine dies between freezing a container and recording it, the record says running; `stop`, `kill` or `rm -f` still recover it.

**3.1b result (2026-12-11): `docker stats` done.**
- The cgroup v2 figures come from containerd's task metrics, converted the way dockerd's `statsV2` does: CPU in nanoseconds plus throttling, `memory.stat` under v2's names, memory.events `oom` as `failcnt`, block I/O as read and write bytes per device, and pids.
- The engine adds what the machine knows:
  - `system_cpu_usage` and `online_cpus` from `/proc/stat`;
  - the machine's memory as the limit of an unlimited container;
  - the network interfaces from `/proc/<pid>/net/dev`, without loopback, and none for host networking.
- Streaming matches dockerd:
  - a sample every second, each carrying the previous CPU figures;
  - `stream=false` sends the second sample, so CPU % is real; `one-shot` sends the first;
  - a container that is not running streams samples with only its ID and name, so `docker stats -a` shows zeros until it starts;
  - removing the container ends the stream;
  - `stream=true&one-shot=true` gets a 400.
- Checked with `docker stats` (streamed, `--no-stream`, `-a`, `--format`) and `docker compose stats`. A busy loop shows about 100%.
- Found while checking: `--memory`, `--cpus` and `--pids-limit` are not applied at all yet (no cgroup limits in the spec). Stats will report them once they are; to be fixed together with 3.1d `docker update`.

**3.1c result (2026-12-11): `docker cp` and `docker export` done.**
- The archive endpoints work like dockerd's: `HEAD` stat with the base64 `X-Docker-Container-Path-Stat` header, `GET` as a tar, and `PUT` to unpack a tar, compressed or not.
- How it works:
  - Like dockerd ≥ 25, `cp` runs on one OS thread in a private mount namespace, rooted (pivot_root, else chroot) in the container's tree, with its binds, volumes and generated `/etc` files on top. Paths and symlinks resolve as inside the container, and nothing it mounts reaches the machine.
  - A running container's own rootfs mount is reused. A second overlay mount of a live upper layer is undefined behaviour (the kernel warns), and a file `cp` writes would not reliably show up in the container.
  - A stopped container's snapshot is mounted for the duration of the copy.
- What works:
  - copying out: files, symlinks kept or followed with `-L`, and `dir/.` contents;
  - copying in: to the rootfs, volumes and binds under the shared home;
  - stopped containers;
  - dockerd's errors: read-only volume, read-only rootfs, not a directory, file not found;
  - `copyUIDGID` (`cp -a`), with the user resolved in the container's own passwd.
- `export` tars the rootfs only, without volumes, as dockerd does.
- Found and fixed on the way: without a TTY, `attach` scanned piped stdin for the detach keys, so a binary holding ctrl-p ctrl-q cut stdin off and `docker run -i … < file` hung. dockerd scans only with a TTY.
- Also found: `--pid host` is not supported yet.

**3.1d, part 1 (2026-12-11): resource limits and `docker update` done.**
- Before this, `HostConfig.Resources` was ignored. Now `--memory`, `--memory-swap`, `--memory-reservation`, `--cpus`, `--cpu-shares`, `--cpu-period/--cpu-quota`, `--cpuset-cpus/--cpuset-mems`, `--pids-limit` and device I/O throttles go into the OCI spec, mapped as dockerd maps them. As with dockerd, swap defaults to twice the memory.
- Validation is dockerd's, with the same messages.
  - The engine reads what the machine's cgroup v2 tree offers, as dockerd's sysinfo does.
  - What the kernel cannot do is discarded with dockerd's warnings: swappiness, OOM-killer disable and I/O weight (the sax kernel has no `io.weight`).
  - Real-time CPU settings are refused.
- `docker update`:
  - It merges into the container's limits and restart policy with dockerd's conflict checks.
  - It updates the running task, then the stored containerd spec, because sax creates the containerd container at `create`, not per start. So a stopped container gets the new limits at its next start.
  - A failure leaves the container as it was.
- OOM kills are now recorded: `State.OOMKilled`, and an `oom` event before `die`. They are read from the stopped task's `memory.events` before its cgroup goes.
- Review fixes: swap accounting is probed (from the root group via a short-lived child group), so without it memory is limited without swap and a warning, as dockerd does. Update conflicts are 409. A refused update restores the old spec. A failed save undoes the task update, explicitly lifting limits the container did not have.
- Checked in the kernel's cgroup files and with the CLI:
  - a busy loop at `--cpus 0.5` runs at about 50%;
  - `--pids-limit` stops forks;
  - an OOM-killed container shows exit 137 and `OOMKilled=true`;
  - compose `mem_limit`/`cpus` and `deploy.resources` work.
- Also found: containers get no `/sys/fs/cgroup` mount (dockerd mounts it read-only).

**3.1d, part 2 (2026-12-11): `docker diff` and `docker commit` done.**
- `diff` compares the container's rootfs with its image, with go-archive's `ChangesDirs` as dockerd uses. A running container's own rootfs mount is read; if the task exits mid-walk (its teardown unmounts it), the walk runs again on the snapshot.
- Containers now get dockerd's init layer: an `<id>-init` snapshot between the image and the container, holding `/.dockerenv`, the `/etc` hosts, hostname and resolv.conf mount points, `/dev/pts`, `/dev/shm`, `/proc`, `/sys`, `/dev/console` and `/etc/mtab`. So `diff` and `commit` leave those out, as with dockerd. The paths resolve inside the rootfs, so an image's symlinks cannot place them outside it. `rm` removes the init snapshot.
- `commit`:
  - writes the diff as a gzip layer, then a config (dockerd's `generateCommitImageConfig`) and an OCI manifest, names the image or leaves it dangling, and unpacks it;
  - builds on the image the container was created from (by ID), and checks that its layers are the ones under the container's snapshot, so a tag moved or removed since changes nothing;
  - takes `--change` with dockerd's commit instructions (CMD, ENTRYPOINT, ENV, EXPOSE, LABEL, ONBUILD, STOPSIGNAL, USER, VOLUME, WORKDIR, HEALTHCHECK) through BuildKit's Dockerfile parser, then merges with the container's config as dockerd's `merge` does;
  - pauses a running container by default (`--no-pause` to skip). The op lock covers only the checks and the pause, so a long commit does not hold up `stop` or `rm`.
- `image inspect` shows `Comment` from the last history entry (`commit -m`).
- Checked with the CLI: diff of running and stopped containers, commit with changes, author and message, untagged commits, empty commits, a commit after its base tag moved or was removed, a container that exits during `--no-pause`, and dockerd's errors for bad changes, signals and names.

**3.1e result (2026-12-11): the remaining API gaps are closed.**
- `docker search` queries the index's v1 search as dockerd does: Docker Hub for plain names (official images without `library/`), `host/name` for other registries.
  - It applies dockerd's filters (`is-official`, `stars`, deprecated `is-automated`, with dockerd's strict booleans) and limit range (1–100, default 25).
  - It sends basic auth when the client has credentials, but never to a host with userinfo, and never after an https→http redirect.
  - Loopback registries fall back to http.
- `GET /distribution/{name}/json` resolves the reference at its registry and returns the descriptor and platforms; attestation manifests are left out. A denied repository is a 401, a missing tag a 404.
- `GET /images/{name}/attestations` returns BuildKit's in-toto statements for the platform's manifest, filtered by predicate type. An image pulled without its attestation manifest is a 404, as with dockerd's containerd store.
- `PUT /volumes/{name}` gives dockerd's 503 (cluster volumes need swarm).
- `GET /containers/{id}/attach/ws`: websocket attach with binary frames, never multiplexed.
- `--pid host`, `--pid container:<ref>`, and `--cgroupns host|private`.
  - `--pid container:` is joined at each start and needs the target running. The target is pinned by a pidfd: if it exits while the joiner starts (its PID could then be another process's), the joiner is killed.
  - Containers that join another's namespaces start last on boot.
  - A private cgroup namespace is the default, with the container's own `/sys/fs/cgroup` mounted read-only (read-write when privileged), so tools see their own limits (`memory.max`).
- `docker ps` takes all of dockerd's filters: `ancestor` (resolved to image IDs), `before`, `since`, `volume` (name or destination), `network` (name or ID prefix), `publish` (the container port, from `-p`, so stopped containers too), `expose`, `isolation`, `is-task`.
- sax-init reaps orphaned zombies as PID 1. Its own children are tracked from start under the reaper's lock, so it never takes an exit status that `exec.Cmd.Wait` is waiting for.
- The stray anonymous volume seen twice in ci-vol could not be reproduced: `run --rm -v`, `rm -v` and an exiting container all leave none.
- With this, every Engine API 1.57 operation outside swarm and plugins is served.
- Found by testcontainers-go: a container created on the default bridge and connected to a user-defined network before it starts got the host's resolvers, so aliases did not resolve. Any user-defined network now brings the embedded DNS, as in dockerd.

**3.2 (2026-12-11): the compatibility suite runs in CI** after the docker CLI checks:
- testcontainers-go: Redis with a log wait and a published port, exec, copy both ways, logs, a network with aliases, with Ryuk on.
- The devcontainers CLI: `up` with `containerEnv` and `postCreateCommand`, then `exec` in the bind-mounted workspace.
- testcontainers-java and the VS Code smoke test are still to add.

**3.3 (2026-12-11): `sax cm context`.**
- `sax cm context [machine]` writes a docker CLI context (`sax`, or `sax-<machine>`) straight into `$DOCKER_CONFIG` or `~/.docker`, in the CLI's own layout, so no docker CLI is needed to set it up. It makes the context current and keeps the rest of `config.json` (auths, credential helpers).
- `ls`, `rm` and `default` (back to docker's own context) are also there.
- `sax cm context link [machine]` links `/var/run/docker.sock` to the machine through sudo, only when asked. It needs `--force` to replace a link pointing elsewhere, and never touches a real socket (another engine).
- Checked with the real docker CLI (`docker context ls`, `docker ps`, `docker version`) using a throwaway `DOCKER_CONFIG`.

**4.1a (2026-12-11): `sax cmm`, first part.** `internal/cmm` loads compose files with compose-go (v2.16, which still builds with the Go 1.24 the release uses) and drives the machine's Docker API through the moby client.
- **Loading:** `compose.yaml` and its overrides, `.env`, `COMPOSE_*`, profiles, extends and include, `-f`/`-p`/`--profile`/`--env-file`/`--project-directory`.
- **Labels:** it writes docker compose's own labels (project, service, number, config hash, image ID, depends_on), so `docker compose ls/ps/down` see sax projects.
- **Commands:**
  - `up` (attached, or `-d`), `down [-v] [--remove-orphans]`, `ps`, `logs [-f]`, `exec` (TTY, `-T`, `-d`, `-u`, `-w`, `-e`, `--index`, the command's exit code), `restart`, `stop`, `start`, `pull`, `config [--services]`.
  - Flags may follow service names, as with compose.
- **`up`:**
  - Networks and volumes are created; external ones must exist.
  - Each service starts once its dependencies are `service_started`, `service_healthy` or `service_completed_successfully`.
  - Replicas (scale, `deploy.replicas`), and scale-down removes the extras.
  - A container is recreated when its config hash or image changes, or when the service it joins with `network_mode: service:` was recreated. `--force-recreate`/`--no-recreate` apply.
  - Orphans are reported, or removed with `--remove-orphans`.
  - Pull policies, including errors the registry reports in the pull stream.
- **Conversion:**
  - Ports and expose (with ranges), environment, healthcheck, restart and `deploy.restart_policy`, resources (top-level and `deploy.resources`), ulimits, devices, logging, init, tmpfs and DNS.
  - Volumes: named volumes, binds (short syntax creates the host path, as compose does) and tmpfs. File secrets and configs are mounted read-only.
  - Networks: with aliases, priority and `ipv4_address`. `service:` references in `network_mode`, `pid`, `ipc`, `uts` and `volumes_from` are resolved, and `platform` is honoured.
- **Unsupported keys** give an error naming each one: swarm `deploy.mode`, non-bridge networks, environment and external secrets and configs, link aliases, `external_links`, `ipv6_address`/`mac_address`, `container_name` with replicas, models, gpus, providers.
- **Not yet:** `top`/`events`/`cp`. The config hash is sax's own, so switching between `docker compose up` and `sax cmm up` recreates the containers once.

**4.1b (2026-12-11): build, run, --wait.**
- **`build [--no-cache] [--pull] [-q] [SERVICE...]`:** each `build:` runs through the same sax-build helper as `sax cm build`, on the machine's BuildKit, tagged `<project>-<service>` (or `image:`) and with `build.tags`. Supported: `context`, `dockerfile`, `dockerfile_inline`, `target`, `args`, `labels`, `no_cache`, `pull`. `secrets`, `ssh`, `additional_contexts`, `cache_to`, several platforms, entitlements and a build network fail with their names.
- **`up`:** builds a missing image, or every one with `--build` or `pull_policy: build`. `--no-build` refuses to build.
- **`run`:** brings up the service's dependencies (not with `--no-deps`), and attaches before starting, so no output is lost. It returns the command's exit code. Also: `--rm`, `-d`, `-T`, `--name`, `--entrypoint`, `-e`, `-u`, `-w`, `--service-ports`. A one-off never restarts, carries the oneoff label, and gets the service's profile enabled, as in compose.
- **`up --wait [--wait-timeout S]`:** implies `-d`, then waits until each container is running, healthy where it has a healthcheck. A one-shot another service waits on with `service_completed_successfully` must instead exit 0.
- Checked on the machine: a Dockerfile build with build args, `up --build --wait` (healthy), an inline Dockerfile, `run --rm` of a profile service (its dependency comes up healthy first), and a `run` exit code of 5.

**4.1 check (2026-12-11): awesome-compose.** All 39 samples in Docker's awesome-compose load with `sax cmm config`. `wordpress-mysql`, `prometheus-grafana` and `flask-redis` come up with `up --wait` and answer over HTTP. They found one engine bug, fixed in #44: containerd's default spec mounts a tmpfs on `/run`, which hid MariaDB's `/run/mysqld`. Open: the machine shares only `$HOME` with the VM, so a bind source elsewhere (`/tmp`, `/Volumes`) arrives empty. Docker Desktop also shares `/tmp`, `/private` and `/Volumes`.

**4.2a (2026-12-11): project view.** `sax cmm view [-a|-d]` and `sax cmm up --view` open a sax session `cmm-<project>`, one tab per service, as `sax net up` does for apps.
- Each tab is a shell running `sax cmm … _tab SERVICE`: the service's published ports as `http://localhost:PORT` lines (the status bar shows them as the tab's ports), then its logs.
- Each container has its own log stream, so replicas restart independently. A restarted container is picked up from its new start (the engine's clock), a recreated one from its first line, and a stopped service shows a waiting line. A stopped machine is waited out.
- A second `view` adds tabs for new services and leaves open tabs alone. `sax cmm down` closes the view.
- sax records the views it opens (`~/.sax/cmm-views`), so it never adds tabs to, or closes, a session someone else named `cmm-…`. A machine other than `default` is part of the name (`cmm-<machine>-<project>`).
- Plain `up` keeps compose's attached logs.

**4.2b (2026-12-11): compose services as sax net apps.** An app in `.sax.lan` (or a `.sax.net` project) can be `cm: <service>`, with an optional `compose: FILE` (default: `compose.yaml` in the app's `cwd`). `cm` is a fourth run kind beside `cmd`, `nx` and `npm`, so exactly one is set.
- `sax net up` gives it a tab that runs `sax cmm up -d <service>`, then the service's URLs and logs as in a `sax cmm view` tab. The published ports show in the status bar.
- `sax net project app add|set … --cm <service> [--compose FILE]` edits it.
- `sax net down` closes the tab but leaves the service running on the machine. `sax cmm down` stops it.
- The app's vnet address and routes reach the container since 4.3.

**4.3 (2026-12-11): compose services behind the gateway.**
- **`cm` apps in a router get routes and names.** A view tab running inside a router (`sax net up`) registers its service's published TCP ports in the router's listener registry, as the shim does for an app's listeners. `<app ip>:<container port>` → `127.0.0.1:<host port>`, owned by the tab process, so the entries lapse with it.
  - Gateway routes (`shop.lan/* -> web:80`) reach the container.
  - So do the router's other apps, by name (`http://web/`, `db:5432`).
  - Routed ports must be published; an ephemeral `ports: ["80"]` is enough.
- **Plain compose projects.** `sax cmm net [-a|-d]` and `sax cmm up --net` make a sax net project of the compose project:
  - a router named after it (as a DNS label), with one app per service;
  - a route `<svc>.<project>/*` to each service's first published TCP port, so the service is at `http://<svc>.<project>.localhost:7480`, or `http://<svc>.<project>` after `sax net register`;
  - services without a published port are named in a note.
  - `up --net` brings up the services it was given (with its flags), then opens their apps. `sax cmm net`, like `view`, only shows the project; the apps never run `up` themselves, so they can't race.
  - A machine other than `default` is part of the router name. `COMPOSE_*` variables reach the apps.
  - sax records which project and machine made each router, and refuses a router of that name it didn't make for this project (`my_shop` and `my-shop` map to the same name). `sax cmm down` brings its router down and removes it.
  - Registry entries are withdrawn when the service stops, the machine can't be reached, or the tab ends. Ports published on another host IP aren't registered.
- Checked on the machine: the gateway route and a Node app reaching a compose service by name in a `.sax.lan` project, `up -d --net` serving `http://web.<project>.localhost:7480`, and `down` leaving no router, view or marker behind.
- Limit, as for every vnet app on macOS: the shim can't load into SIP-protected binaries (`/usr/bin/curl`), so those can't resolve router names.

**5.1 (2026-12-11): the engine runs natively on Linux.**
- **The default machine is the host.** On Linux, `sax cmm`, `sax cm build` and `sax cm context` use the engine on this host (`/run/sax/engine.sock`, its BuildKit at `/run/sax/buildkit/buildkitd.sock`; `SAX_ENGINE_SOCK`, `SAX_BUILDKIT_SOCK`).
  - Errors say how to start the service or join the `sax` group. `sax cm machine status` reports the engine; VM-only commands and other machine names explain that Linux has no machines.
- **Services.** `sax-engine.service` and `sax-buildkitd.service` run on the system containerd, which they start but never restart (Docker may share it). The socket belongs to the `sax` group (`sax-engine --group`), like dockerd's `docker` group. Docker can stay installed: sax has its own namespace, bridge, networks and sockets.
- **Packages** (`packaging/linux`):
  - a tarball with `install.sh` (into `/usr/local`; `--uninstall [--purge]`), holding sax, sax-build, the engine, BuildKit 0.35.1 and the CNI plugins, downloads checked against pinned checksums;
  - deb and rpm packages from the same files (nfpm, into `/usr`), whose scripts make the group and enable the services; removal keeps `/var/lib/sax`.
- **The suite on three distributions, with no VM.** The Docker CLI checks moved to `engine/compat/cli-suite.sh`, which CI's Engine workflow runs. `packaging/linux/test-distro.sh` boots a distribution with systemd in a privileged container, installs sax with its package manager or `install.sh`, starts a registry, and runs the suite with pinned docker CLI 29.10.2, compose 5.8.1 and buildx 0.39.1.
  - Passed: Ubuntu 24.04 (containerd 2.2.1; tarball and deb), Fedora 43 (2.2.10; tarball and rpm), Arch (2.4.3; tarball). The Linux workflow runs these on every change.
  - The suite's negative checks (`! cmd`) now fail it: bash's `set -e` skips them, so they had never been enforced. One was stale (`-p` refused, from before 1.4b) and is gone.
  - testcontainers and devcontainers still run only on CI's Ubuntu runner.
- Still to do: an Arch package (PKGBUILD). The release step came with the canary of 2026-12-24.

**5.2 (2026-12-11): rootless.**
- **`sax-rootless.sh` and the `sax-rootless` user unit.** rootlesskit 3.4 (shipped, checksum pinned) makes the user, mount, PID, cgroup and network namespaces. Inside, as the namespace's root, the script starts the distribution's containerd (its own config and state in `~/.local/share/sax`), BuildKit and the engine. The Docker API is at `$XDG_RUNTIME_DIR/sax/engine.sock`. `--cgroupns` with `--evacuate-cgroup2` and the unit's `Delegate=yes` let the engine set container limits.
- **Networking:** slirp4netns, else gvisor-tap-vsock (containers can then reach the host's loopback; the launcher says so). pasta only when asked for, since its forwarding ignores bind addresses.
  - With the builtin port driver, the engine exposes each published port on the host through rootlesskit's API and withdraws it with the listener. With pasta's implicit driver, pasta forwards ports itself; the engine asks rootlesskit which driver it has.
  - The distributions' pasta is also too old for rootlesskit's options; the packages recommend slirp4netns.
- **Packaging:**
  - Dependencies: `uidmap`/`shadow-utils` and `iproute2`.
  - An AppArmor profile lets sax's rootlesskit create user namespaces. It is installed only where AppArmor restricts them, so AppArmor 3 hosts never see the `userns` rule.
- **The suite, rootless, on three distributions.** `test-distro.sh ROOTLESS=1` creates a user, enables lingering and the user unit, and runs the registry inside rootlesskit's namespaces (where the engine's `localhost:5000` is). It then runs the whole Docker CLI suite as that user.
  - Passes on Ubuntu 24.04 (deb), Fedora 43 (rpm) and Arch (tarball), in CI on every change.
  - The CI runner lifts Ubuntu's `apparmor_restrict_unprivileged_userns`. The test images make `newuidmap` setuid, since its file capabilities don't survive the image layers.
- **Limits:** containers get no AppArmor profile (the engine can't load one). Ports below 1024 need `ip_unprivileged_port_start`. Stopping the unit stops the containers, as with rootless Docker.

**5.3 (2026-12-11): security defaults and systemd units.**
- **Containers get dockerd's defaults.**
  - **seccomp:** Docker's default profile, applied after the capabilities so `--cap-add` widens it. `seccomp=unconfined`, or a profile file read with moby's own loader (includes and excludes by capability, archMap, the old `name` field). An empty profile is refused.
  - **AppArmor:** the engine's `sax-default` profile (`docker-default` names it too). It is loaded when a container needs it and it isn't loaded. A profile that can't load fails the create rather than running the container unconfined. Rootless engines use none.
  - **no-new-privileges** is off unless asked for. containerd's default spec turns it on, which had broken setuid programs in sax containers until now; the suite caught it.
  - **Other options:** `systempaths=unconfined` (sent by the CLI as empty `MaskedPaths`/`ReadonlyPaths`), `writable-cgroups`, and SELinux `label=` where SELinux is enabled.
  - **Privileged** containers run unconfined. **Unknown options** are refused at create. `/info` lists seccomp, apparmor, selinux and rootless.
  - The suite checks real containers' seccomp mode and NoNewPrivs, a profile that blocks `mkdir`, the opt-outs, and the AppArmor profile where the host has it.
- **`sax cmm systemd [--user] [-o DIR]`, Quadlet-style:**
  - A oneshot unit per compose project: `up -d --remove-orphans` on start, `stop` on stop, after the engine (system, or with `--user` the rootless engine).
  - Paths are absolute and escaped for systemd; control characters are refused. `--project-directory` keeps `.env` and relative paths.
  - test-distro installs a unit, starts and stops it (a `--user` unit in rootless runs).
- **Limits:** SELinux MCS labels reserved with `label=` are not released when the container is removed. The unit doesn't capture the shell's environment (use an env file).

**Canary: sax cm monitor (2026-12-24): alerts and a health endpoint for a server running real compose stacks.**
- **`sax cm monitor`** is its own long-running process, so it notices the engine itself dying. `packaging/linux/sax-monitor.service` runs it (shipped in the tarball and the `sax-cm` packages, not enabled), configured by `/etc/sax/monitor.env`.
- **Alerts** (`internal/cmmonitor`), from the engine's `/events` stream (reconnected with backoff, resumed with `since` after the last event seen):
  - `die`: a container exits non-zero. A user stop, kill or `rm -f` is not alerted: the engine publishes `kill` before that `die`, as dockerd does (the engine now also does so for `rm -f`, which killed without one). A kill counts for 2 minutes and until the next start.
  - `oom` (and not a second `die` for the same exit), `unhealthy` and `healthy` again, `restart_loop` (3 unexpected dies of one container within 5 minutes, also with exit 0).
  - `engine_down` when `/_ping` has failed for 30 s, `engine_up` when it answers again; `disk_low` and `disk_ok` for the filesystem of `/var/lib/sax` (under 10% or 5 GiB free).
  - One alert per container and kind per 5 minutes; the rest are counted and the latest is sent, with the count, when the cooldown ends. `--project` limits container alerts to one compose project.
- **Delivery:** `--webhook` (repeatable, or `SAX_MONITOR_WEBHOOK`) in `json`, `slack` (also Discord's `/slack`) or `ntfy` (text body, `Title`/`Priority`/`Tags` headers), per webhook with `FORMAT+URL`. Each webhook has its own queue and worker, 10 s per attempt and 4 attempts with backoff (no retry on 4xx but 408/429); a full queue drops and counts. Logs and errors show only a webhook's scheme and host. `sax cm monitor test` sends a test alert and exits 1 if any webhook fails.
- **`GET /health`** on `127.0.0.1:9419`: JSON with the engine, running/unhealthy/restarting containers and the disk; 503 when the engine is down, a watched container is unhealthy or the disk is low. **`GET /metrics`** in Prometheus text (no client library): `sax_engine_up`, `sax_containers{state}`, `sax_containers_unhealthy`, `sax_disk_free_bytes`, `sax_disk_total_bytes`, `sax_disk_low`, `sax_monitor_alerts_{sent,failed,dropped,suppressed}_total`.
- **Checked:** table tests (event sequences, rate limit, engine and disk transitions, formats, delivery retries and timeouts) and an end-to-end test against a fake engine on a unix socket with a fake webhook, under `-race`, 97% coverage. The Engine workflow runs `engine/compat/monitor-suite.sh` against the real engine: an `exit 3` container reaches a local receiver, a `docker stop` doesn't, and `/health`, `/metrics` and `test` answer.
- **Limits:** alerts held in memory are lost if the monitor restarts; containers unhealthy before it started are reported by `/health` but not alerted; a reconnect replays only what the engine still keeps (its last 1024 events, none from before an engine restart); no TLS or auth on the endpoint (keep it on loopback or behind a proxy).

**Canary (2026-12-24): Linux engine packages in releases.**
- **What a release adds**, for amd64 and arm64: `sax-engine-linux-<arch>.tar.gz` (the 5.1 tarball with `install.sh`; it unpacks to `sax-<version>-linux-<arch>/`) and the `sax`, `sax-term` and `sax-cm` debs and rpms. They are listed in `SHA256SUMS` like every other asset; the signed `modules.json` flow is unchanged and ignores them.
- **One script:** `packaging/linux/release-assets.sh ARCH OUTDIR` runs `build-tarball.sh --packages` and gives the tarball its stable name. release.yml's `linux-engine` job runs it for both arches (cross-built on amd64, CGO off), and the release job collects the assets.
- **Proof on every PR:** the Linux workflow's `release-assets` job runs the same script for both arches, checks the tarball's contents and the debs' architecture, and uploads them (`sax-engine-linux-<arch>`). `release-install` verifies them against their `SHA256SUMS`, then installs the amd64 tarball (`install.sh`) and the amd64 debs (apt) on Ubuntu 24.04 with systemd (`test-distro.sh`) and runs the Docker CLI suite.
- **Server install:** documented in `packaging/linux/README.md` (curl, `sha256sum -c`, `sudo ./install.sh`; or apt/dnf).
- **Limits:** saxvm is not in the release assets (its kernel build would add an arm64 kernel build to every release). The arm64 assets are built but not installed in CI (`test-distro.sh` is amd64-only). `SHA256SUMS` is not signed. No apt/rpm repository yet (8.1).

**6.1 (2026-12-13): Windows, the machine in WSL 2.**
- **The machine is a WSL 2 distro**, `sax-NAME`.
  - It is imported from `sax-wsl-amd64.tar.gz`: the guest image's root, now built for amd64 too, with QEMU for arm64 images, plus sax-init and sax-engine. It is published with the guest image.
  - `sax-init wsl NAME` runs containerd, BuildKit and the engine until `sax-init stop`.
- **`sax.exe` is its own helper** (`sax cm machine wsl-daemon`).
  - It starts from a terminated distro, so nothing a killed helper left behind survives.
  - It serves `\\.\pipe\sax-NAME-docker` and `-buildkitd`, open to the user, SYSTEM and administrators only. Each connection is relayed through `wsl.exe … sax-init dial`.
  - Stop goes through a named event; a kill also terminates the distro. A stale machine.json counts only while its pipe exists.
- **Bind mounts:** `sax-engine --host-paths=wsl:DISTRO` maps `C:\x` to `/mnt/c/x` and the machine's own `\\wsl.localhost\DISTRO\x` to `/x`. Other distros' paths are refused.
- **Networking:** WSL distros share one network namespace that outlives them. Each machine has its own bridge (`sax-NAME`), and a stale one is removed at start. Published ports reach Windows' localhost through WSL's forwarding.
- **Testing:** GitHub's Windows runners can't run WSL 2, so the test bed is a Windows 11 VM with nested virtualization.
  - `engine/compat/windows-suite.ps1` checks the pipe relay, `C:\` binds, ports, build, sax cm build, compose, sax cmm and a restart.
  - The Linux CLI suite also passes inside the distro.
- **Limits:**
  - `--cpus`, `--mem`, `--disk` and `--no-home` don't apply; WSL's own `.wslconfig` does.
  - A new distro image needs `sax cm machine rm` and start: data isn't migrated.
  - Two machines running at once can pick the same default subnet.
  - Each pipe connection costs a `wsl.exe` start (about 0.1 s).
  - `sax.exe` can't be replaced while a machine runs.
  - binfmt entries are global to the WSL VM.
  - No arm64 Windows distro yet.

**7.1 part 1 (2026-12-13): `--isolation vm` through Kata Containers.**
- **The engine has a runtime table**, as dockerd's `--add-runtime`: `runc`, `kata` when `containerd-shim-kata-v2` is on the engine's PATH, and `--add-runtime NAME=SHIM`. `docker run --runtime NAME` picks one, `--isolation vm` the VM runtime (`--vm-runtime`, else `kata`). Inspect shows the runtime; `/info` lists them.
- **Every Kata runtime (`io.containerd.kata*`) is a VM runtime** and refuses what a VM can't share: `--network host` (also by the host network's ID), `--network`/`--ipc`/`--pid` `container:`, `--pid host`, `--ipc host`, `--privileged`. Nothing joins a VM container's namespaces either: the machine sees only its VMM.
- **Fails closed:** the shim comes from the container's stored runtime name; a name the engine no longer has is an error, never runc.
- **What differs in a VM:** `docker top` is refused (use `docker exec ps`); network connect/disconnect needs the container stopped; `docker stats` reads the cgroup v1 figures Kata reports from inside the VM.
- **Checked:** `engine/compat/vm-suite.sh` on a KVM runner with Kata 4.4.0: the guest kernel differs from the host's, exec, stdin, exit codes, bind mounts both ways, a published port, outbound network, logs, `--memory`, the refusals and their messages, stop/start/restart, VM-to-VM DNS, and a start-to-exit time.
- **Next:** Kata in the Linux packages (or `sax cm vm-runtime install`), the Mac machine (nested virtualization on M3 and later, or a VZ VM per container), WSL, and the 300 ms boot target.

**7.1 boot time (2026-12-14): Kata is about 2 s, its VM cache doesn't help.**
- **Measured:** `engine/compat/vm-boot.sh` times 7 start-to-exit runs of runc and of `--isolation vm`. The `vm` CI job runs it on each of Kata's hypervisors.

  | Median start→exit | VM | runc |
  |---|---|---|
  | CI (nested KVM), qemu | 3238 ms | 176 ms |
  | CI (nested KVM), Cloud Hypervisor | 2022 ms | 251 ms |
  | CI (nested KVM), Dragonball | 2693 ms | 174 ms |
  | Bare metal, Cloud Hypervisor | 1868 ms | 374 ms |
  | Bare metal, Dragonball | 2676 ms | 382 ms |

- **Kata's VM templating is ruled out.** Kata 4's runtime-rs has no pool of pre-booted VMs, only templating, and templating needs `shared_fs` off (so no bind mounts, which sandbox workspaces need) and the blockfile snapshotter instead of overlayfs. `kata-ctl factory init` has no Dragonball plugin. Kata's own figure for the gain is 0.82 s → 0.6 s, still double the target.
- **Our runs are about 1 s slower than Kata's published figure**, with some runs near 0.9 s, which points to a fixed wait in the shim. Kata's logs didn't show where.
- **The way to 300 ms** is a sax-native microVM on Linux: Cloud Hypervisor run directly with `sax-init` and virtio-fs, the design of the Mac spike that booted in 178 ms. Kata stays available as `--runtime kata`.

**7.1 saxvm plan (2026-12-14): our own VM runtime, `io.containerd.saxvm.v1`.**
- **Spike result:** `spike/vmboot` (virtiofsd, then Cloud Hypervisor with Kata's kernel and a 1.5 MB stdlib Go init in an initramfs, running `/bin/true` chrooted in an Alpine rootfs over virtio-fs) goes from start to exit in **155–178 ms** on the laptopserver. virtiofsd is ready in 3–4 ms; the init starts at 0.05 s of guest uptime. Kata's extra ~1.7 s is in its shim and agent, not the VM.
- **Shape:** a containerd shim v2 (`containerd-shim-saxvm-v1`, built on `pkg/shim` like runc's) that boots one VM per container, and a guest agent (`saxvm-agent`, PID 1 of the initramfs). They talk over Cloud Hypervisor's hybrid vsock with the same framed protocol the Mac machine uses. Everything above containerd (logs, exec, stats, networks, the egress proxy) stays the engine's existing code. `--isolation vm` prefers saxvm over Kata when both exist.
  - **Root and mounts:** virtiofsd shares one per-container directory holding the snapshot's rootfs and a bind of each mount source. The agent mounts it and assembles the OCI root inside the VM.
  - **Network:** the shim creates a tap in the container's netns and redirects it to the CNI veth with tc (as Kata does). The agent sets the address, routes and `/etc/resolv.conf` from what the shim reads in the netns.
- **Part 1:** run, stdin/stdout/stderr and TTY, exit codes, kill and signals, the rootfs, bind mounts, env/cwd/user, CNI networking and published ports, delete. Checked by `vm-suite.sh` and `vm-boot.sh` in CI with a target of 300 ms start to exit.
- **Part 2:** exec, resize, stats from the guest's cgroup, `--memory`/`--cpus` as the VM's size, OOM events, pause/resume.
- **Part 3:** our own small kernel config, and shipping Cloud Hypervisor, virtiofsd, the kernel and the agent in the Linux packages (3a, done); then the Mac machine (nested virtualization) and WSL (3b).

**7.1 saxvm part 1 (2026-12-14): `io.containerd.saxvm.v1`.**
- **Pieces:** `engine/saxvm/proto` (frames over vsock), `plan` (OCI spec to the VM's mounts and first process), `vmm` (virtiofsd and Cloud Hypervisor, the initramfs built from the agent, the hybrid vsock handshake, `/etc/sax/saxvm.json`), `agent` (PID 1: mounts, processes, pty, network, reaping), `hostnet` (a tap per veth, tc redirect both ways), `shim` (the task API). Binaries: `containerd-shim-saxvm-v1`, `saxvm-agent`.
- **Works with containerd 1.x and 2.x.** The engine uses the system containerd (1.7 on Ubuntu 24.04, 1.6 on Debian 12). containerd's v2 shim runner only speaks the new bootstrap protocol, so the shim has its own runner: it answers either start protocol and serves the task API as both v2 and v3 (the messages are the same on the wire).
- **Container semantics in a VM:** when the container's first process exits, the agent kills everything else in the VM, as the kernel does to a PID namespace. A SIGKILL to the container ends the VM from the host and reports 137, so it can't depend on the guest. `--memory` and `--cpus` size the VM. Stats are the host-side cgroup of the VMM and virtiofsd. Exec runs in the same VM.
- **Selection:** the engine adds `saxvm` when `containerd-shim-saxvm-v1` is on PATH and prefers it over Kata for `--isolation vm`.
- **Checked:** unit tests (the protocol, plan, launcher with fake processes, agent and host network as root, the shim's task service against a fake guest, both task API versions), and `vm-suite.sh` on saxvm with `VM_RUNTIME=saxvm`, on the laptopserver (containerd 1.7) and in the `saxvm` CI job.
- **Boot:** start to exit through the engine is about 480–530 ms on the laptopserver, against 374 ms for runc on the same machine and 1868 ms for Kata. The VM adds about 160 ms, in line with the spike. The rest is the engine and containerd path that runc pays too.
- **Host safety (from review):** the guest is untrusted, and virtiofsd shares a directory with it. Before the VM starts, the top of that directory is sealed read-only, so the guest can't plant symlinks or rename what the host later cleans up. Cleanup unmounts only what mountinfo lists, with `UMOUNT_NOFOLLOW`. Binds are `nosuid,nodev`, and read-only binds are read-only with every submount (`mount_setattr`). The console and VMM logs on `/run` are emptied past 1 MiB.
- **Process limits in the guest:** an exec helper applies the spec's capabilities (Docker's default set unless changed), `no_new_privs`, rlimits and umask before exec, so `--cap-drop` and `--security-opt no-new-privileges` work.
- **Not yet:** pause and resume, live resource updates (`docker update` on a running VM), OOM events, checkpoints. Seccomp and masked paths aren't applied in the guest. The container's root is a chroot, not a mount namespace, so a root process keeping `CAP_SYS_CHROOT` can reach the VM's own files (the agent and the read-only share), but not the host. The VM stays the boundary.

**7.1 saxvm part 2 (2026-12-14): pause, live resizing, OOM.**
- **Pause and unpause** stop and restart the whole VM through Cloud Hypervisor's API socket (`vm.pause`, `vm.resume`). The task reports PAUSED, and exec is refused until it resumes.
- **`docker update --cpus/--memory`** resizes the running VM (`vm.resize`). VMs boot with room to grow: `--cpus boot=N,max=<host CPUs>`, and virtio-mem hotplug up to the host's memory (`max_cpus` and `max_memory_mib` in `/etc/sax/saxvm.json` lower that). The room costs little at boot: over 9 `docker run --rm` boots on the laptopserver, the fastest is the same with the host's 20 CPUs and 61 GiB as with 2 CPUs and 1 GiB (620 against 628 ms), and the medians differ by at most about 35 ms, within the noise. The agent brings hot-added CPUs online, and memory comes online by itself (`memhp_default_state=online`). An update the VM can't meet is refused with the reason: memory below what it booted with (boot memory can't be unplugged), or more CPUs or memory than its maximum. So is an update while paused. Other resources (pids, blkio, devices) mean nothing to a VM and are ignored.
- **OOM:** the agent reports the guest kernel's OOM kill count. It goes in every exit frame, so the count is known before the exit is reported, and on the control channel as it grows, where the shim publishes TaskOOM, at most once a second, since the guest is untrusted. The shim adds it to its metrics, where the engine reads `OOMKilled`.
- **Checked:** unit tests (the API client against a fake server, sizing, the service's pause, update and OOM paths, the agent's onlining and OOM watcher), and `vm-suite.sh` with `VM_RUNTIME=saxvm`: pause, an exec refused while paused, 1 to 2 CPUs and 256 MiB to 1 GiB live, an OOM kill with exit 137 and OOMKilled true.
- **Not yet:** checkpoints.

**8.1 part 1 (2026-12-14): the Mac release, signed and notarized.**
- **What a release ships for the Mac:**
  - the signed `sax-darwin-ARCH` and `ss-darwin-ARCH` (for `sax update`);
  - `sax-darwin-ARCH.tar.gz`;
  - `sax-VERSION-darwin-ARCH.pkg`, which installs under its own prefix, `/usr/local/sax`, and links `sax` and `ss` into `/usr/local/bin`. It is signed with the Installer identity, notarized and stapled, and installs only on its own architecture. Because it keeps to its own prefix, it never resets the owner of `/usr/local/bin` and the like, which Homebrew owns on Intel Macs.

  On Apple silicon the tarball and pkg also hold the container machine:
  - `libexec/sax/sax-machine`, Developer ID-signed with the hardened runtime and the virtualization entitlement;
  - `libexec/sax/sax-build`;
  - `share/sax/machine/initrd.gz`, which carries this version's engine (`machine/build-initrd.sh`).

  The guest is arm64, so Intel Macs get `sax` and `ss` only. `packaging/macos/package.sh` does all of it. `keychain.sh` imports the Developer ID `.p12` into a throwaway keychain and passes identities by SHA-1, so no name or team ID appears in the public log. The secrets are listed in `packaging/macos/README.md`. Without them, a release still builds: the binaries are ad-hoc signed and not notarized, and no pkg is made.
- **The guest image is downloaded, not packaged:**
  - `sax cm machine start` fetches the kernel and root filesystem from the `guest-v*` release pinned in `internal/machine/guest_pin.go`, which `machine/pin-guest.sh TAG` writes from the release's `.sha256` files. The hashes are compiled into the signed binary, and each download is checked before it replaces anything.
  - A stamp file marks what sax downloaded, so a newer pin replaces only those files, never a dev install's. While a file is swapped the stamp reads `replacing`, so a swap cut short is downloaded again. Partial files are cleared before a download.
  - Only Apple silicon downloads the guest.
  - The packaged layout is found from `<prefix>/bin/sax`, following Homebrew's link into its keg. Its helper and initrd win over the ones an older `install-dev.sh` left in `~/.sax/machine`, since the initrd carries this sax's engine.
- **Homebrew:** your formulas (`packaging/homebrew/generate-formulas.sh`, published to the tap when `HOMEBREW_TAP_TOKEN` is set) now install the Mac tarball: `bin/sax`, plus the machine's helpers and initrd under the keg. `sax update` is refused for Homebrew and pkg installs, and its hints name `brew upgrade sax` or the new pkg.
- **Also:**
  - The release builds with the Go of `engine/go.mod` (the newest of the three modules).
  - The release publishes a `SHA256SUMS` file.
- **Checked:**
  - Unit tests: the packaged and linked layouts, downloads verified, stamped, kept and replaced, a bad hash refused with nothing left behind, the pkg receipt.
  - `package.sh` locally: arm64 and amd64 tarballs and an unsigned pkg; `sax-machine` carries the entitlement. The payload check fails CI if AppleDouble files reach the pkg.
- **Not yet:**
  - A `guest-v*` release has to be cut, then pinned (`machine/pin-guest.sh`). Until then a packaged machine has no guest to download, and `sax cm machine start` says what's missing.
  - Notarization runs only once the secrets exist.
  - apt and rpm repositories, winget, and auto-update of a pkg install come in the next parts.

**7.2 part 3 (2026-12-14): sandbox logs, live policy, presets, VMs.**
- **`sax cm sandbox logs [-f] [--tail N] NAME`**: the proxy's decisions for the sandbox (time, `allow`, `credential`, `deny` or `error`, method, `host:port`, and why it was refused). The engine keeps the last 1000 per network in memory and serves them as JSON lines at `GET /sax/networks/{ref}/egress/log?tail=N&follow=1`. With `follow`, the watch starts before the backlog is read, so a decision may show twice but is never missed. A slow reader drops decisions rather than slowing the proxy. The engine log still has every decision.
- **`sax cm sandbox policy NAME [--add RULE]... [--remove RULE]... | [--set RULE,...]`** prints or changes the allow-list while the sandbox runs (`PUT /sax/networks/{ref}/egress`). The engine stores it on the network (so it survives an engine restart) and swaps it into the running proxy atomically. New connections follow it at once; open tunnels keep going. Credential hosts stay on the list whatever the change (removing one warns), and `--set ""` denies everything else. Rules match as the engine reads them (case, a trailing dot); removing a `@preset` takes off whichever of its hosts are there. The CLI reads, changes and writes the whole list, so two changes at the same moment can lose one.
- **Presets:** `@npm`, `@pypi`, `@github`... in any rule list, or `--allow-preset npm,pypi`. They expand in the CLI (and MCP) to the hosts each tool's own docs give (alpine, anthropic, crates, debian, github, gitlab, go, maven, npm, openai, pypi, rubygems, ubuntu), so the engine only ever sees hosts. A mirror or private registry still needs its own rule.
- **The engine adds the proxy variables** (`HTTP(S)_PROXY`, `ALL_PROXY`, `NO_PROXY` and their lower-case twins) to any container created on a sandbox network, unless the container sets one of them itself. A plain `docker run --network sax-sandbox-x` or a compose service then works without `-e`. `NO_PROXY` covers the network's subnet (containers on it talk directly) unless the container sets its own, and setting only `NO_PROXY` keeps the proxies.
- **`--vm`** runs the sandbox with `--isolation vm` (saxvm, 7.1): the agent gets its own kernel as well as the egress wall.
- **MCP:** `allow_preset` and `vm` on `sax_cm_sandbox_run`, and two new tools, `sax_cm_sandbox_logs` (the last N decisions, at most 1000) and `sax_cm_sandbox_policy` (show, add, remove, or set; an empty `set` denies everything but the credential hosts). 38 tools in all.
- **Checked:** unit tests for the decision ring, the endpoints (with follow), the live swap and its survival across a restart, presets, the CLI and MCP. In engine CI, a running sandbox is refused `example.org`, the log shows the denial, `policy --add` lets it through without a restart, and `--remove` blocks it again. A plain `docker run` on the sandbox network reaches an allowed host, and `--allow-preset alpine` runs `apk update`. The VM suite (Kata and saxvm) runs a VM container on a sandbox network: allowed through the proxy, refused off the list, and no way around it.

**7.2 part 2 (2026-12-14): the credential proxy.**
- **`sax cm sandbox run --cred HOST[:PORT]=env:NAME|file:PATH[,header=NAME][,scheme=WORD]`** (and `creds` on `sax_cm_sandbox_run`, which takes `env:` sources only: an agent mustn't send the server's files to a host it names). The default is `Authorization: Bearer <secret>`; another header gets the secret alone, and `scheme=` sends it as it is. The secret is read by the CLI from its environment or a file, never given on the command line (shell history, `ps`). Errors name the variable or file, never the value. HOST is added to the allow-list on its port (443 by default).
- **The engine's proxy ends TLS for those hosts only.** A CONNECT to a credential host gets a certificate from the sandbox network's own CA. Each request then goes on over a new TLS connection to the host the CONNECT named, dialled through the policy and verified against the system's roots, with the header set (the sandbox's own value is replaced). Every other host stays an end-to-end tunnel.
  - The CA is name-constrained to the network's credential hosts, so even its key can't vouch for any other host. A name type it has no host of (addresses, or names) is excluded outright. Its key stays in the engine's memory, and it lasts as long as its network.
  - Leaf certificates last a week at most and are renewed in memory.
  - Decisions are logged as `egress credential GET host:port`, never with the value.
- **How secrets travel:** the network carries only the hosts (`sax.egress.creds`). The values go to `PUT /sax/networks/{ref}/credentials`, sax's own endpoint, which takes exactly one credential per listed host. The plan said `/sax/sandboxes`; it's per network, like the proxy.
  - The engine keeps the values in memory only: never in the network's options, inspect output, files or the container.
  - On a Mac they reach the machine's engine but never the container.
  - The engine writes the CA certificate (`ca.pem`) and a bundle (the engine host's roots, then the CA: `bundle.pem`) under its network store. The CLI mounts them read-only at `/etc/sax/sandbox/`, with `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` and `PIP_CERT` pointing at the bundle and `NODE_EXTRA_CA_CERTS` at the CA.
- **An engine restart drops the values**, and the proxy then refuses those hosts ("re-run the sandbox") rather than letting the sandbox reach them without the credential.
- **`sax-engine --egress-upstream-ca FILE`** adds CAs to trust for credential hosts (a company CA; CI uses it for its test upstream).
- **Checked:**
  - Unit tests: interception, the header replaced, no Host fronting, upstream verification, a name-constrained CA, withheld hosts after a restart, the CA files and their cleanup, the endpoint, and the CLI's parsing and wiring.
  - Engine CI: an HTTPS echo server with its own CA (`engine/compat/tlsecho`) is reached through `--cred`. The token arrives as `Authorization` or `x-api-key` in place of the sandbox's `Bearer fake`, and is in neither the container's environment nor its files, nor in either inspect. Without `--cred` the same host stays end-to-end TLS (the sandbox can't verify it).
- **Limits:**
  - The sandbox can use a credential for any method and path on its host. An upstream that reflects request headers (TRACE, echo or debug endpoints) hands the value back. Give sandboxes narrowly scoped tokens.
  - HTTP/1.1 between the sandbox and the proxy (HTTP/2 upstream).
  - Tools that ignore the CA variables and the system bundle (some pin certificates) fail TLS for credential hosts.
  - Plain `http://` to a credential host gets no credential.

**7.1 saxvm part 3b (2026-12-14): saxvm in the Mac machine (nested virtualization).**
- **Nested virtualization:** `sax-machine` turns it on for `-cm` and `-docker` machines where the Mac supports it (an M3 or later, macOS 15 or later; `-nested=false` turns it off). The guest kernel starts at EL2 and `/dev/kvm` exists in the machine.
- **The machine's own kernel:** Linux 6.18.68 (`machine/kernel/build.sh arm64`), from the same pinned source as saxvm's guest kernel. Its config is Kata 3.17.0's, which the machine used before, moved to 6.18 with `olddefconfig`, plus KVM, the legacy iptables tables (optional since 6.17), TUN and tc redirect (saxvm's host networking), and tmpfs xattrs. The build fails if `olddefconfig` would change the config. A guest-v* release now publishes it with the image.
- **The parts:** the shim and agent ship in the initrd, and sax-init copies them into the image's root at boot with the engine. Cloud Hypervisor, virtiofsd and the guest kernel ship in the image (the `saxvm` build context, from `build-assets.sh arm64`), and in the WSL distro for amd64. guest-image.yml builds both and checks the WSL tarball holds every part.
- **arm64 has no CPU hotplug:** Cloud Hypervisor boots an arm64 guest with a device tree, no ACPI, and hot-adds CPUs only through ACPI. So on arm64 a VM keeps the CPUs it booted with (`max` = `boot`), and `docker update --cpus` is refused with that reason. Memory still grows (virtio-mem).
- **Clock:** the machine's clock stood still while the Mac slept (2 days behind broke apt's signature checks). The daemon now checks every 30 s and sets the guest's clock with `sax-init settime` when the Mac slept (its wall clock ran ahead of its monotonic clock), retrying until it works, and every 10 minutes. Each try gives up after 15 s, so a guest that doesn't answer can't stall it.
- **Fixes found nested:** the agent's vsock connect used Linux's 2 s default. Nested, that expired after the host had accepted, so the shim's setup went into a dead connection ("broken pipe", about one suite run in three). The agent now waits 10 s, as long as the shim waits for it. Setup errors carry the end of the guest console. `vm-suite.sh` tells a VM from the engine's host by `boot_id`, since the machine and the guest both run 6.18, and it runs from a Mac (`TMPDIR` in the shared folder).
- **Checked:** a machine booted from the build outputs alone (no manual steps) lists the `saxvm` runtime, and the full VM suite passes against it from the Mac four times in a row, guest kernel 6.18.68 (best start to exit 1.1–1.3 s nested, against about 0.5 s on bare metal). The laptopserver's suite still passes.
- **Not yet:** saxvm in WSL 2 needs nested KVM in WSL and is untested; release.yml doesn't publish the sax-vm packages yet. The clock sync sets the machine's clock, not that of a saxvm VM running inside it: a VM container that lives through a Mac sleep keeps its stale time until it restarts.

**7.1 saxvm part 3a (2026-12-14): sax's own VM parts, in the Linux packages.**
- **Its own kernel:** Linux 6.18 LTS (6.18.68), configured from `allnoconfig` with `packaging/saxvm/kernel.config` plus a per-arch fragment: virtio over PCI, virtiofs, vsock, virtio-net and virtio-mem, CPU hotplug, namespaces, cgroups v2, seccomp, overlayfs and netfilter. The build fails if an option doesn't survive (a missing dependency). The source is pinned by sha256 and checked against the stable signing key.
- **virtiofsd** 1.15.0, built static (musl) from its crates.io release; **Cloud Hypervisor** v55.0's static release binary. `packaging/saxvm/build-assets.sh ARCH OUTDIR` builds all three in Docker, every source pinned by version and sha256: 31 MB together on amd64.
- **Packaging:** with `SAXVM_ASSETS`, `build-tarball.sh` adds `vm/` to the tarball (`install.sh` installs it) and builds a `sax-vm` deb and rpm. That package installs the shim in `/usr/bin` and the agent, kernel, Cloud Hypervisor and virtiofsd in `/usr/libexec/sax`, then restarts the engine so it sees the runtime. The shim also looks in `../libexec/sax` next to itself (the tarball's `/usr/local`), so no `saxvm.json` is needed.
- **Checked:** the laptopserver's VM suite on these parts instead of Kata's (guest kernel 6.18.68, best start to exit 508 ms, the same as with Kata's kernel). CI's saxvm job now boots them (built once, cached by the hash of `packaging/saxvm/`), and every rootful distribution test (Ubuntu tarball and deb, Fedora rpm, Arch tarball) installs saxvm from the package or tarball and runs a container in a VM on that distribution's containerd.
- **Not yet (part 3b):** arm64 assets are scripted but not built in CI; release.yml doesn't publish the sax-vm packages yet; saxvm in the Mac machine (nested virtualization) and in WSL.

**7.1 saxvm part 2b (2026-12-14): hardening inside the VM.**
- **Seccomp:** the spec's profile (Docker's default unless `--security-opt seccomp=...`) is compiled to classic BPF in pure Go (`engine/saxvm/seccomp`), since the agent is a static binary without libseccomp. The syscall tables for amd64 and arm64 are generated from `golang.org/x/sys` (`go run gen_sysnum.go`). Every OCI comparison works on 64-bit arguments. A syscall from another ABI (i386, x32, arm32) kills the process whatever the default, as libseccomp's bad-arch action, so a deny-list profile can't be bypassed through a compat ABI. The exec helper installs the filter in runc's order: last with `no_new_privs`, before dropping privileges without it. The helper is not dumpable until it execs, so nothing in the container can ptrace it before the filter is on. It gets its spec over a pipe, not the environment, so large profiles fit. `SCMP_ACT_NOTIFY` is refused. It's tested by running the programs in `x/net/bpf`'s interpreter.
- **Masked and read-only paths** from the spec (`/proc/kcore`, `/proc/sys`...), as runc applies them.
- **The container's root is the VM's root:** after setup the agent moves it to `/`, detaches the share and empties the initramfs, as `switch_root` does. A process that escapes a chroot finds an empty initramfs, not the share or the agent. The agent keeps the VM's own sysfs (the container's is read-only) for CPU hotplug. It refuses a container whose `/proc` isn't procfs, since the helper is `/proc/self/exe`, and it reads the kernel's capability count before the switch. A switch that fails partway powers the VM off.
- **The agent accepts vsock connections only from the host** (CID 2), so a process in the container can't ask it to run anything.
- **Checked:** unit tests (the compiler, the helper installing a filter with and without `no_new_privs`, masks, read-only paths, the initramfs cleanup leaving mounts alone), and `vm-suite.sh`: Docker's default profile refuses `unshare`, `seccomp=unconfined` allows it, `/proc/kcore` reads empty, `/proc/sys` is read-only, and neither `/init` nor `/run/sax` exists.

**7.3 (2026-12-14): MCP tools for `sax cm` and `sax cmm`.**
- **36 tools in `sax mcp`**, next to the session tools. Each answers JSON (ids, names, states, ports, exit codes) and takes an optional `machine` (default `default`; on Linux the host engine).
  - Machine: `sax_cm_machine_status | list | start | stop`.
  - Images: `sax_cm_image_list | pull | rm`. Networks and volumes: `sax_cm_network_*`, `sax_cm_volume_*` (`list | create | rm`).
  - Containers: `sax_cm_run | create | start | stop | restart | rm | ps | inspect | logs | exec`.
  - Sandboxes: `sax_cm_sandbox_run | list | rm`.
  - Compose: `sax_cmm_up | down | ps | logs | restart | stop | start | pull | exec | config`. A project is picked by `file`, `project_name`, `project_directory`, `profile` and `env_file`, as sax cmm's flags do.
- **They reuse the CLI's code paths, not the binary:** the Docker API client `sax cmm` connects with, `cmm.Runner` for compose, `sandbox.Run/List/Remove`, and `machine.Manager`. The sandbox workspace checks moved to `internal/sandbox` so the CLI and MCP share them.
- **Bounded, never streams:** logs are the last N lines (default 100, max 5000), and each output stream keeps its last 64 KiB, with `truncated` set when bytes are dropped. `run` and `sandbox_run` with `detach: false`, and `exec`, wait at most `timeout` seconds (default 120, max 600) and return the exit code with stdout/stderr.
- **Destructive tools** (`rm`, `image_rm`, `network_rm`, `volume_rm`, `sandbox_rm`, `cmm_down`) need an explicit name or project, as the kill tools do. A running container needs `force`, and `down` removes volumes only with `volumes`.
- **Limits:** `sax_cmm_up` is always detached (no `--view`/`--net`), and `sax_cmm_down` doesn't close a `sax cmm view` session. No TTY or stdin for exec and attached runs. Calls are synchronous: a long pull or `up` holds the server until it ends or times out (10 minutes).

**Canary: volume backup and restore (2026-12-24).** For a first real (losable) web + Postgres stack on a Linux server with the native engine.
- **Engine:** `GET /sax/volumes/{name}/export[?compress=gzip][&pause=1]` streams the volume's data as a tar; `PUT /sax/volumes/{name}/import[?replace=1]` fills it from a tar or tar.gz (detected).
  - Kept: owners, modes (setuid, setgid, sticky), times, symlinks as they were, hard links, and on Linux extended attributes where the filesystem takes them. Sockets are left out; devices and FIFOs are skipped on import and counted.
  - Every read and write goes through an `os.Root`: names with `..`, absolute names, and anything that would follow a symlink or hard link out of the volume are refused (400), on export too, so a container can't make the engine read a host file.
  - `pause=1` freezes the running containers that mount the volume while it is read and unfreezes them afterwards on a context of its own, also when the client goes away or a pause fails. Containers paused by the user stay paused.
  - Import unpacks into `_data.import` and swaps it in only when the whole archive is in, so a bad archive leaves the volume as it was; an interrupted swap is repaired when the engine starts. It refuses a volume with data unless `replace`, and a volume a running container mounts (409). A container can't start on a volume being restored, and an export or import can't overlap another or a removal.
- **CLI:** `sax cm volume backup VOLUME [-o FILE|-] [--no-pause]` (default `VOLUME-<UTC>.tar.gz`, plain tar for `.tar`) and `sax cm volume restore VOLUME FILE|- [--replace]`. The archive is parsed as it arrives (tar end, gzip checksum), written through a temporary file, 0600, fsynced and renamed only when whole; it prints the entries, bytes and sha256.
- **Compose:** `sax cmm backup [-o DIR] [--keep N] [--no-pause]` writes every named volume (external ones too) to `DIR/<project>/<volume>-<UTC>.tar.gz` (default `DIR`: `backups/` in the project), keeps the newest N per volume (7; 0 keeps all), and goes on past a failing volume but exits 1. `sax cmm restore [--replace] VOLUME FILE` takes the compose name or the engine's. `sax cmm systemd --backup daily|hourly|weekly|monthly|<OnCalendar> [--backup-dir DIR] [--keep N]` adds `sax-cmm-<project>-backup.service` and a `.timer` (`Persistent=true`) with the project unit's escaping.
- **Checked:** unit tests (round trip of a tree with every kind of entry, 12 escape attempts, broken and truncated archives, pause and unpause on errors with the fake runtime, the HTTP endpoints, the client's checks, rotation, the units); the CLI suite (a volume backed up while its container writes, restored with owners, modes and links, an escaping archive refused); the Engine workflow (`sax cm volume` and a compose project's backup, rotation and restore); test-distro's rootful unit check (the timer's service backs up a project volume).
- **Limits:** a pause gives a crash-consistent copy, not a database dump (Postgres recovers from it as after a power cut; `pg_dump` remains the logical backup). Restoring onto an engine with fewer privileges (rootless with a narrower ID map) fails on owners it can't set rather than changing them. Backups stay on the host unless you copy them off.

**7.2 plan (2026-12-12): agent sandboxes, in three PRs.**
- **Where the proxy runs: in the engine, per network.** Like the embedded DNS, the engine serves a proxy on the gateway of each network created with `-o sax.egress.allow=...`. That's the host side of the container on every platform (the Mac's VM, a Linux host, rootlesskit's namespace) with no sidecar image to ship, and any Docker client (compose, `docker run`) gets the same sandbox. Only `--internal` networks may carry it, so the proxy is the only way out.
- **Part 1 (this PR): egress policy and `sax cm sandbox`.**
  - `engine/egress`: an HTTP forward proxy (absolute-form HTTP and CONNECT). Rules are `example.com`, `*.example.com` (subdomains only), addresses and CIDRs, each with an optional `:port`, or `*` for every public host. An empty list denies everything.
  - Private, loopback, link-local, CGNAT and multicast addresses are refused unless an address rule lists them. The check is on the address actually dialled, so DNS rebinding can't reach the host or cloud metadata. Plain HTTP goes to the URL's host only (no `Host` fronting). Only clients in the network's subnet are served. Each decision is logged by the engine.
  - `sax cm sandbox run [--allow RULE]... [--workspace DIR|--no-workspace] [-e] [-u] [-d] [--rm] IMAGE [CMD]`: a network `sax-sandbox-<name>` per sandbox (re-created with the current list on each run), `HTTP(S)_PROXY`/`ALL_PROXY` and lower-case twins pointing at the gateway's `:3128`, and the workspace (default: the current directory) bind-mounted at the same path as the working directory. On a machine VM it must be under `$HOME`. `sax cm sandbox ls | rm`.
  - **The network is walled off from the host**, not only left without a default route. Per bridge, iptables lets in only the gateway's proxy port and DNS (INPUT) and drops everything forwarded in or out (FORWARD). IPv6 is turned off on the bridge. The rules are re-applied when the engine starts and removed with the network; if they can't be applied, joining fails. The rules stay after an engine stop, since containers outlive it.
  - **More hardening:**
    - The proxy also refuses the engine host's own addresses and zoned v6 addresses. An address rule's port also holds when the address is reached by name.
    - Limits: 256 connections, timeouts for headers, requests and idle connections, a 10-minute idle limit on tunnels, and tunnels closed when the network goes.
    - The port is `sax-engine --egress-port` (default 3128). The engine records it on the network as `sax.egress.port`.
  - **Sandbox containers** run with all capabilities dropped except those package managers need (no `NET_RAW` or `NET_ADMIN`) and with `no-new-privileges`.
    - The workspace must exist and is resolved through symlinks. `/`, `$HOME`, and anything containing or inside `~/.sax` or the engine's socket directory are refused unless `--unsafe-workspace`.
    - `sandbox rm` and `run` leave alone any container or network of that name that sax didn't make for the sandbox.
  - Checked: the CLI suite and a `sax cm sandbox` step in the Engine workflow.
    - Allowed and denied HTTP and CONNECT, and a disallowed port. Denials must be the proxy's 403 with `X-Sax-Egress: denied`.
    - No route around the proxy. A host port on the gateway can't be reached. No `NET_RAW`, and `NoNewPrivs` is set. Unsafe workspaces are refused.
- **Part 2: credential proxy.** For hosts with a credential rule (`--cred api.github.com=env:GH_TOKEN`, header and scheme per rule), the engine's proxy terminates TLS with a per-sandbox CA and adds the header upstream. The CA certificate is mounted into the sandbox (`SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, `GIT_SSL_CAINFO`). The CLI hands secrets to the engine through a `/sax/sandboxes` endpoint, kept in memory only, never in network options, inspect output, or the container. On the Mac they reach the VM but never the container. Hosts without a credential rule stay tunnelled, not intercepted.
- **Part 3: polish.** `sax cm sandbox logs` (the proxy's decisions per sandbox), a policy update without restarting the sandbox, presets (`--allow-preset npm,pypi,github`), the engine adding the proxy variables to every container on a sandbox network (so plain `docker run --network` works without `-e`), and `--isolation vm` (7.1) for a VM boundary.
- **Limits:** non-HTTP protocols (ssh, raw TCP, UDP) have no way out, except through CONNECT for clients that support it. A sandbox can't publish ports (the firewall drops the replies), and where br_netfilter is loaded, containers on the same sandbox network can't reach each other. git over ssh needs `ssh -o ProxyCommand` with CONNECT or an https remote. IPv6 sandbox networks aren't supported (the engine has none yet).

### Phase 1: Core runtime

| # | Milestone | Done when |
|---|---|---|
| 1.1 | **Images:** pull, push, login (credential helpers, keychain), images, rmi, tag, inspect, save, load, multi-arch selection. | Docker Hub, GHCR, ECR and private registries work. |
| 1.2 | **Containers:** create, run, start, stop, kill, rm, ps, inspect, rename, wait, with the common `run` flags (`-d -it --rm -e --env-file -p -v --mount -w --name --entrypoint --user --hostname --label --cpus --memory --init`). | Unit tests map flags to the OCI spec, using docker's own flag tests as the reference. |
| 1.3 | **I/O:** logs (`-f`, `--since`, `--tail`, json-file plus rotation), attach, exec (`-it`), cp, top, stats. Containers are sax sessions (`sax -a cm.<name>`). | `exec -it` and attach feel native, with resize and signals. |
| 1.4 | **Networks:** create, ls, rm, connect and disconnect; bridge networks with an embedded DNS server (service and alias names); `-p` through machine forwarding; `--network host\|none\|container:`. | Containers reach each other by name. Published ports are reachable from the Mac. |
| 1.5 | **Volumes and lifecycle:** named volumes, tmpfs, health checks, restart policies (supervised by the engine), events, `system df`, `system prune`. | Restart and health behave like Docker in table tests. |

### Phase 2: Build

| # | Milestone | Done when |
|---|---|---|
| 2.1 | `sax cm build` on BuildKit: `-t -f --build-arg --target --no-cache --pull`, `.dockerignore`, context streamed from the Mac, plain and TTY progress, output straight into containerd's store. | Node, Go and multi-stage projects build. A rebuild with nothing changed finishes in under 2 s. |
| 2.2 | Secrets (`--secret`), `--ssh`, cache import and export (registry, local), `--output`, build contexts, multi-platform (`--platform linux/amd64,linux/arm64` with QEMU or Rosetta in the guest). | Real-world Dockerfiles from popular repos build identically to Docker. |
| 2.3 | `buildx`-compatible API surface (`/build`, BuildKit session over the Docker API). | `docker build` and `docker buildx build` work against the sax socket. |

### Phase 3: Docker API compatibility, certified

| # | Milestone | Done when |
|---|---|---|
| 3.1 | Fill in the remaining Engine API endpoints and versions (target API ≥ 1.47), `/events` streaming, hijacked attach and exec, `/containers/{id}/archive`, `/system/df`. | Endpoint coverage matrix ≥ 95% of what real clients call (measured from traffic captures). |
| 3.2 | **A compatibility suite in CI**, run against sax: the docker CLI e2e subset, `docker compose` e2e, testcontainers-go and testcontainers-java examples, the devcontainers CLI, and the VS Code Dev Containers smoke test. | The suite is green. It is the definition of done for every later change. |
| 3.3 | `DOCKER_HOST` integration: `sax cm context use`, a docker-context entry, an optional `/var/run/docker.sock` symlink (with consent). | IDEs pick up sax with no configuration. |

### Phase 4: Compose and sax UX

| # | Milestone | Done when |
|---|---|---|
| 4.1 | Native `sax cmm` on compose-go: up, down, ps, logs, build, exec, restart, pull, config. Supports `depends_on` conditions, health checks, profiles, named volumes, project networks, `restart`, `env_file`, extends and include. | Your Angular + Nest + Postgres stacks and the top open-source compose files come up. Unsupported keys give a clear error. |
| 4.2 | One view per project with one tab per service, status-bar ports, `runtime: cm` apps in `.sax.lan`. | `sax cmm up` looks like `sax net up`. |
| 4.3 | vnet: `<svc>.<project>.localhost` gateway routes, `.lan` names, routes for compose services. | Compose apps sit behind the gateway with real names. |

### Phase 5: Linux native

| # | Milestone | Done when |
|---|---|---|
| 5.1 | The engine runs directly on Linux (rootful) against the system containerd or a bundled one. Packaged as deb, rpm and a static tarball, with a systemd unit. | The phase 3 suite passes on ubuntu, fedora and arch with no VM. |
| 5.2 | Rootless: rootlesskit, slirp4netns or pasta, user namespaces, fuse-overlayfs or native overlay. | Rootless passes the suite. |
| 5.3 | Security defaults: a seccomp profile (Docker's), capabilities, no-new-privileges, AppArmor and SELinux labels, cgroup v2 limits. Generate systemd units from compose and sax files (Quadlet-style). | It's usable on servers and CI runners. |

### Phase 6: Windows and emulation

| # | Milestone | Done when |
|---|---|---|
| 6.1 | A Windows host with the machine on WSL2 (the sax WSL code already exists) or Hyper-V, plus a named-pipe Docker socket. | The suite passes on Windows. |
| 6.2 | x86 images on ARM: Rosetta in the VZ guest, binfmt and QEMU fallback, in both build and run. **Done early, with 2.2.** | `--platform linux/amd64` works on Apple silicon. |

### Phase 7: Differentiators

| # | Milestone | Done when |
|---|---|---|
| 7.1 | `--isolation vm`: one microVM per container (spike `saxvm` model), with the same CLI and API. | Untrusted images run with a VM boundary. Boot is under 300 ms. |
| 7.2 | Agent sandboxes: an egress policy proxy (allow-list, deny-all), a credential proxy (secrets stay on the host), workspace mounts at the same path. | sbx-equivalent `sax cm sandbox`. |
| 7.3 | Full MCP: `sax_cm_*` / `sax_cmm_*` tools for everything, with structured status. | An agent can drive the whole lifecycle. |

### Phase 8: Distribution and proof

| # | Milestone | Done when |
|---|---|---|
| 8.1 | Signed and notarized Mac installer, brew cask, apt and rpm repos, winget, auto-update (the updater exists). | One-line install on every OS. |
| 8.2 | Docs site, a migration guide ("from Docker Desktop", "from Podman"), and published reproducible benchmarks against Docker Desktop, Podman and OrbStack (boot, pull, build, bind-mount I/O, memory). | Public numbers. |

## 5. Working rules

- **Compatibility is measured, not assumed.** From phase 0.4, every engine endpoint is tested against Docker's behaviour. From phase 3, the real clients' suites gate every merge.
- **Parity before differentiators.** Phases 1–4 come first. Nobody switches for vnet names if `docker run` flags behave differently.
- **Spike the risky part first** (0.1, then 7.1), as with `spike/vnet` and `spike/vm`.
- **CI layout:** Linux runners run containerd + buildkitd + the engine directly (no VM) for `internal/engine` integration tests with `-race`. VM end-to-end tests run on the Mac (`//go:build vm`), because hosted macOS runners can't nest virtualization. Add a self-hosted Mac runner when phase 3 starts.
- **Release on every milestone:** branch → PR → merge commit → tag.
- **Binary size:** the containerd client only lives in the engine (guest/Linux), not in the Mac CLI. The Mac `sax` only speaks the Docker API over a socket, which keeps it small.
- **Licensing:** keep upstream copyright headers on borrowed files and list the sources in `NOTICE`.

## 6. Estimates (one developer with AI)

| Phase | Effort |
|---|---|
| 0 Foundations | 3–4 weeks |
| 1 Core runtime | 6–8 weeks |
| 2 Build | 3–4 weeks |
| 3 Docker API certified | 4–6 weeks |
| 4 Compose + UX | 4–5 weeks |
| 5 Linux native | 5–8 weeks |
| 6 Windows + emulation | 4–6 weeks |
| 7 Differentiators | 4–6 weeks |
| 8 Distribution | 3–4 weeks |

**Milestones along the way:**
- **Usable daily on the Mac** (phases 0–2): about 3–4 months.
- **Replaces Docker Desktop on the Mac**, with tools working through the API (phases 0–4): about 5–7 months.
- **Credible Docker/Podman replacement on Mac, Linux and Windows** (all phases): about 10–14 months.

## 7. Risks

| Risk | Mitigation |
|---|---|
| Docker API surface is large and quirky | Use moby's own API types. Capture real client traffic to prioritise. The phase 3 suite catches regressions. |
| Bind-mount speed (virtio-fs) on `node_modules`-heavy repos | Measure in 0.1. Virtio-fs caching. Suggest a named volume for `node_modules`. Later, look at the approaches of OrbStack and Docker's VirtioFS work. |
| Signing and the entitlement in installers | Only `sax-machine` is signed. `sax` stays unsigned. |
| Kernel features (nftables, TUN, modules) | Move from the Kata kernel to our own pinned config in 0.2 or 1.4. |
| Upstream drift (containerd, BuildKit, compose-go) | Pin versions. Renovate. The compatibility suite runs on every bump. |
| Disk space | A sparse data disk with a size cap, plus `sax cm machine df` and `sax cm system prune`. |
| Scope creep toward Kubernetes or production | Out of scope until phase 8 is done. |
