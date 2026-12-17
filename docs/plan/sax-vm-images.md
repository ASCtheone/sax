# VM images: build micro-VMs like Docker images, run them short-lived or kept

Status: phase 1 done (2026-12-17); phases 2 to 5 planned.

## Goal

A micro-VM is built the way a Docker image is, with its packages, languages and services inside it. Then it runs in one of two ways:

- **Short-lived:** every run starts from the image, and the VM is gone when the command ends. This is what `docker run --isolation vm` does today. sax adds its own commands so the docker and sandbox flags aren't needed.
- **Kept:** a named VM with its own disk. You stop it and start it again, and what you installed, the files you changed and its services are still there. It boots a real init (systemd), so postgres, sshd or docker-in-VM start with it, like a small server.

## Decisions (2026-12-17)

| | Decision |
|---|---|
| Kind of VM | Both: short-lived by default, kept with `sax vm create`. |
| Build input | Any Dockerfile, a sax recipe (`sax-image.yaml`) with its builder, or an existing OCI image to add to. |
| Distribution | OCI images in a registry (ghcr, Docker Hub), run by sax. No raw or qcow2 disks. |
| Inside a kept VM | systemd as its init, with services that start at boot. |

## What exists already

- **saxvm** (engine/saxvm) boots one Cloud Hypervisor VM per container, with its own kernel, the root shared over virtio-fs, vsock to the agent, seccomp, live memory growth, pause and OOM. It runs on Linux and in the Mac machine (M3+, macOS 15+).
- **`sax cm build`** (BuildKit) builds any Dockerfile. **`sax cm image`** builds recipes, using the catalogue, the three version-manager styles and the `image new` builder. Prebuilt images go to ghcr.
- **Sandboxes** add the egress proxy and the credential proxy, and work with `--vm`.
- **What's missing:**
  - The saxvm agent is PID 1 and runs the container's processes in its own PID space, so systemd can't be the init.
  - There are no `sax vm` commands beyond `status` and `version`.
  - A kept VM's clock isn't reset after the Mac sleeps (sax-cm.md, part 3b).

## Design

### A kept VM is a saxvm container that isn't removed

containerd keeps a container's writable layer until the container is removed, so a stopped VM keeps its disk. Building on that keeps the whole engine as it is: logs, exec, ports, networks, the egress proxy, pause and resize.

- `sax vm create NAME IMAGE` creates a container with `--isolation vm`, the label `io.sax.vm=kept`, a restart policy of `no`, and an init command. It doesn't start it.
- `start` and `stop` boot and shut down the VM. `stop` sends SIGRTMIN+3, systemd's clean shutdown, and kills the VM after a timeout.
- The disk is the container's snapshot on the machine's data disk. `--disk` (a size quota) is left for later, as noted below.
- The root stays on virtio-fs. A virtio-blk disk (ext4) would be faster for heavy I/O, and is an option for later if measurements call for it.

### systemd in saxvm: an init mode

The agent stays PID 1 of the VM, because it carries exec, signals and the control channel. In **init mode** (the OCI label `io.sax.vm.init=systemd`, or a command of `/sbin/init`), it:

- starts the container's first process in a **new PID namespace**, so systemd is PID 1 there. This is how Docker runs systemd containers.
- mounts what systemd needs: cgroup2 writable for the container (the VM's own kernel, so there's no host risk), `/run` and `/run/lock` as tmpfs, and the `container=sax-vm` environment variable.
- keeps execs in that namespace (`setns`), so `sax vm shell` sees systemd's processes.
- forwards a stop as SIGRTMIN+3 and waits for systemd to exit. This becomes the shim's stop path.

Containers that aren't in init mode stay exactly as they are today.

### The clock

A kept VM lives through Mac sleeps. The shim resets the VM's clock (agent `settime`, as sax-init does) when the machine's clock is reset. The machine daemon already detects a sleep. It will then tell the engine, which tells each running saxvm shim.

### Building

`sax vm build` produces an OCI image labelled `io.sax.vm.init=systemd`, from one of three inputs:

- `sax vm build [-t TAG] PATH` builds a Dockerfile, then adds the **VM layer**.
- `sax vm build -f sax-image.yaml` builds a recipe. The recipe gains:
  - `packages:` (apt or apk names);
  - `services:` (from the catalogue: postgres, redis, docker, sshd...; each installs and enables its unit);
  - `vm: true`, which adds the VM layer.
- `sax vm build --from IMAGE [-f recipe]` uses an existing image as the base.

The **VM layer** installs systemd, dbus (for `systemd-run`, `hostnamectl`...) and the services, masks the units that don't belong in a VM (the gettys on the VM's ttys, which phase 1's test image starts; udev's hardware rules and the like), and sets the label. It is one catalogue component, so it works for Debian and Ubuntu bases. Alpine has no systemd, so it is refused with a reason (OpenRC could come later).

`sax vm new` is the builder (imageform) with two more steps: system packages (free text) and services (multi-select).

### Commands (the vm module)

```
sax vm build [-t TAG] [-f FILE] [--from IMAGE] [--platform P] [--push] [PATH]
sax vm new                              builder: recipe, then build
sax vm run [--sandbox ...] [-p ...] [-v ...] IMAGE [CMD]   short-lived, --rm
sax vm create [-p ...] [-v ...] [--cpus N] [--memory M] NAME IMAGE
sax vm start | stop | restart NAME
sax vm shell NAME [CMD]                 exec a login shell (or CMD) in it
sax vm ls | logs NAME | rm [-f] NAME
sax vm commit NAME TAG                  a kept VM's state as an image
sax vm push TAG | pull TAG
sax vm status | version                 as today
```

- They talk to the machine's engine through the Docker API, as `sax cmm` does. The vm module links the machine and client packages, so it works without cm installed. On a Mac it starts the machine if it's stopped.
- `--sandbox` on `run` and `create` puts the VM behind the egress proxy with the sandbox flags (`--allow`, `--allow-preset`, `--cred`). Without it, a VM has a normal network.
- `--claude` on `run` and `create` signs Claude Code in with the user's login the way `sax cm sandbox run --claude` does (sax-cm.md, 7.2 part 4). The engine's proxy adds the token to `api.anthropic.com`, the VM gets only the placeholder in `CLAUDE_CODE_OAUTH_TOKEN`, and the agent user's `~/.claude.json` has onboarding done. It implies a proxied network: with `--sandbox`, its allow-list plus the `claude` preset; without, every public host (as `sax cm claude network`). The token is never in an image, a VM's disk or a commit. A kept VM loses it when the engine restarts, so `start` puts it back.
- **MCP tools:** `sax_vm_build`, `sax_vm_run`, `sax_vm_create`, `sax_vm_start`, `sax_vm_stop`, `sax_vm_exec`, `sax_vm_list`, `sax_vm_rm`. Output is bounded, as for the other tools.

## Phases

1. **Init mode in saxvm**
   - What changes: PID namespace, cgroup and `/run` mounts, exec with setns, stop via SIGRTMIN+3, and the clock reset for running VMs.
   - Checks:
     - unit tests in agent and shim;
     - `vm-suite.sh` boots a Debian systemd image, which reaches `running` (or `degraded`) in `systemctl is-system-running`;
     - an enabled service starts;
     - `docker stop` shuts it down cleanly;
     - a second start keeps a file written before.
2. **The VM layer and `sax vm build`**
   - What's built: the catalogue component (systemd and masks), recipe `packages:` and `services:` (postgres, redis, sshd, docker), `--from`, and the Dockerfile input.
   - Checks: golden Dockerfiles; CI builds and boots one image per base and arch.
3. **Kept and short-lived VMs: `sax vm run, create, start, stop, shell, ls, logs, rm`**
   - Covers `--sandbox`, `--claude`, `-p` and `-v`, and the machine autostart.
   - Checks: CLI tests against a fake engine; in CI, create, start, install a package, stop, start, and the package is still there.
4. **`sax vm new`, commit, push and pull, and prebuilt VM images**
   - Covers the builder steps and `commit` (a container commit).
   - Prebuilt images: `ghcr.io/asctheone/sax-vm:debian` and `:ubuntu`, plus a full dev VM. They come from the existing weekly workflow.
5. **MCP tools, the README and these docs.**

## Phase 1 (2026-12-17): init mode in saxvm

- **When:** a container whose command is systemd's path (`/sbin/init`, `/usr/sbin/init`, `/lib/systemd/systemd`, `/usr/lib/systemd/systemd`) runs in init mode. The OCI annotation `io.sax.vm.init` (`systemd`, or `none` to opt out) overrides that, once the engine passes annotations through. Every other container runs exactly as before.
- **The init's namespaces:**
  - The agent clones the init with new PID, mount and cgroup namespaces, straight into the cgroup `/sys/fs/cgroup/container` (`CLONE_INTO_CGROUP`). So systemd is PID 1 there, and that cgroup is its root (`0::/`).
  - The agent first hands every controller to that cgroup, and makes the container's cgroup mount writable. The VM is the boundary.
- **The init's helper** sets up the init's own mount namespace before exec:
  - a `/proc` of its PID namespace, with the spec's masked and read-only `/proc` paths applied again;
  - cgroup2 mounted again, so its root is the init's cgroup;
  - tmpfs on `/run` and `/run/lock`;
  - `container=sax`, so systemd skips what belongs to hardware.
- **Exec:** an exec joins the init's PID namespace (the agent starts its helper from a thread that joined it) and its mount and cgroup namespaces (the helper joins them before exec). So `docker exec` sees systemd as PID 1, and `systemctl` and `systemd-run` work. An exec stays outside systemd's cgroup tree, because cgroup v2 refuses processes in a cgroup that delegates controllers. It waits up to 30 s for the init's mounts: the init's helper signals it by closing a pipe when it execs.
- **Stop:** a SIGTERM to an init that runs systemd becomes SIGRTMIN+3, systemd's halt. So `docker stop` shuts the VM down cleanly, without a kill at the timeout. When the init exits, the rest of the VM is killed, as before.
- **The clock:**
  - Each shim watches its wall clock against its monotonic one. After a jump (the host slept, or its time was set), or every 10 minutes, it sends the agent the host's time (`TypeSetTime`, refused before 2020). The agent sets the VM's clock.
  - This covers every saxvm VM, not only init mode. On a Mac, the machine's clock is set after a sleep, which the shims inside see as a jump.
- **Kernel:** nothing to add. Linux 6.18 always builds cgroup namespaces in, since `CONFIG_CGROUP_NS` is gone. A kernel without them fails init mode with a reason. The Mac machine's saxvm kernel is the same 6.18 build from the guest image, so init mode in a VM on a Mac needs only a machine whose initrd carries this agent and shim (the next release).
- **Checked:**
  - Unit tests: detection; mount, signal and readiness helpers; the clock's jump, resync and retry.
  - As root on Linux 6.18: an init in init mode is PID 1 with its own `/proc` (masked and read-only paths kept), `container=sax`, its own cgroup root and tmpfs `/run`; an exec beside it sees it as PID 1, from another mount namespace than the agent's.
  - In CI, `engine/compat/vm-init.sh` on saxvm:
    - a Debian image with systemd boots to `running` (or `degraded`, listing the failed units);
    - systemd is PID 1, and an enabled service runs;
    - `systemd-run` works from an exec;
    - `docker stop` halts it well before the timeout;
    - after `docker start`, a file written before the stop is still there;
    - a plain container isn't in init mode.

## Not in scope (for now)

- **Raw or qcow2 disk exports.** These VMs run only under sax.
- **`--disk` quotas.** The disk is the snapshot's directory, which has no size limit of its own. An ext4 block disk would bring a quota, and comes later if needed.
- **OpenRC** for Alpine VMs.
- **Snapshots and checkpoints** of a running VM (memory state).
- **Windows (WSL)**, where saxvm needs nested KVM and is untested.

## Risks

- **systemd on virtio-fs as root:** a few units expect a block device (`systemd-remount-fs`, fsck). The VM layer masks them, and phase 1 shows which.
- **Nested speed on the Mac:** systemd's boot adds to the 1.1–1.3 s of a nested start. The target is under 3 s to `running` for a minimal Debian, to be measured in phase 1.
- **Disk use:** a kept VM's changes stay in the machine's data disk until `sax vm rm`. `sax vm ls` shows each VM's size.
