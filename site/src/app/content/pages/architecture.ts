import { Page } from '../types';

export const architecture: Page = {
  slug: 'architecture',
  title: 'Architecture',
  summary: 'How the terminal, the container stack, virtual networks, modules and updates fit together.',
  blocks: [
    {
      kind: 'p',
      text:
        'This page explains how sax works inside. You do not need it to use sax, but it helps when something behaves in a way you did not expect, and when you decide where to run what.',
    },

    { kind: 'h2', text: 'The terminal: a daemon and a thin client' },
    {
      kind: 'p',
      text: 'sax uses a client-server model, like tmux and GNU Screen:',
    },
    {
      kind: 'list',
      items: [
        '**The server daemon** owns the PTYs, the sessions, terminal emulation and rendering. It keeps running when clients disconnect, which is why your shells survive a closed window.',
        '**The thin client** is a bubbletea TUI. It connects over IPC, sends keystrokes, resizes and commands, and displays the frames the server has already rendered.',
        '**IPC** uses Unix domain sockets on Linux and macOS, and named pipes on Windows.',
      ],
    },
    {
      kind: 'code',
      lang: 'text',
      code: `CLIENT                              SERVER (daemon)
+------------------+   IPC socket   +----------------------------+
| bubbletea TUI    |<---Frame------| renderer                   |
| View() = frame   |               |   tabbar + panes + borders |
| prefix mode FSM  |---KeyInput--->|   + statusbar              |
|                  |---Resize----->|                            |
|                  |---Command---->| session -> tabs -> panes   |
|                  |               |   pty + terminal emulator  |
+------------------+               +----------------------------+`,
    },
    {
      kind: 'p',
      text:
        'The scripting commands (`--tail`, `--send`, `--status`) and the MCP server talk to the same daemons, so an agent sees exactly what you see. A session\'s daemon is the sax binary that started it: after you install a new sax, running sessions keep the old one until they end.',
    },

    { kind: 'h2', text: 'The container stack' },
    {
      kind: 'p',
      text:
        'The sax engine is a **Docker Engine API** server on top of **containerd**. It speaks API version 1.57 (minimum 1.44, like Docker Engine 29), uses Docker\'s error format, and answers 404 with `not implemented by sax yet` for endpoints it does not have. The docker CLI and `docker compose` work against it, and objects `sax cmm` creates carry compose\'s labels, so both tools see the same projects.',
    },
    {
      kind: 'list',
      items: [
        '**containerd** runs the containers. Everything sax owns lives in its own containerd namespace, `sax`.',
        '**BuildKit** builds images. `sax cm build` and `sax cm image build` send builds to it, and the build client can stream the context from your machine.',
        '**CNI plugins** set up container networking on a bridge called `sax0`, with networks that avoid the host\'s.',
      ],
    },
    { kind: 'h3', text: 'On Linux' },
    {
      kind: 'p',
      text:
        'The engine runs natively, with no VM, as the `sax-engine` and `sax-buildkitd` systemd services on the system containerd. Its Docker API socket is `/run/sax/engine.sock`; state lives in `/var/lib/sax`. With systemd 254 or later, published ports are kept open by systemd while the engine restarts, so containers and their ports survive an engine restart or upgrade. A rootless variant runs containerd, BuildKit and the engine in a user namespace made by rootlesskit.',
    },
    { kind: 'h3', text: 'On macOS: the machine' },
    {
      kind: 'p',
      text:
        'On a Mac, containers run in a **sax machine**: a Linux VM booted with Apple\'s Virtualization.framework. It starts in under a second on Apple silicon.',
    },
    {
      kind: 'list',
      items: [
        '**sax-machine** is a signed helper that owns the VM. It is the only sax binary that needs the virtualization entitlement; `sax` itself stays unsigned and drives it through `sax cm machine`.',
        '**sax-init** is the guest\'s PID 1. It mounts the root filesystem (a read-only erofs image with a tmpfs overlay) and the ext4 data disk at `/var/lib/sax`, then starts containerd, BuildKit and the engine.',
        '**vsock** links host and guest. sax-init says "ready" on vsock port 1024, serves processes for `sax cm machine ssh` on 1025, and forwards published TCP ports on 1026.',
        '**Sockets** are forwarded to the Mac: `~/.sax/machines/<name>/docker.sock` is the engine\'s Docker API, next to `containerd.sock` and `buildkitd.sock`.',
        '**Shares:** your home directory is shared into the VM at the same path through virtio-fs, unless you start the machine with `--no-home`.',
        '**The guest kernel and root filesystem** are downloaded on first start from a pinned `guest-v*` release, and each file\'s sha256 is checked before use. The initrd ships with sax and carries the engine of the same version.',
      ],
    },
    {
      kind: 'p',
      text:
        'With nested virtualization (an M3 or later, macOS 15 or later), `/dev/kvm` exists inside the machine, so saxvm can run containers in their own VMs inside it. The guest\'s clock stands still while the Mac sleeps; the machine resets it after a sleep and every 10 minutes.',
    },
    { kind: 'h3', text: 'saxvm' },
    {
      kind: 'p',
      text:
        '`docker run --isolation vm` (or `--runtime saxvm`) runs a container in its own lightweight VM with its own kernel, using Cloud Hypervisor, virtiofsd and a guest kernel built for it. It needs KVM and runs on the rootful engine. See [saxvm](/guide/saxvm).',
    },

    { kind: 'h2', text: 'Virtual networks' },
    {
      kind: 'p',
      text:
        'A router is a virtual network. Every session in it gets a virtual IP. sax maps those virtual addresses to real loopback sockets, so it needs neither root nor network namespaces:',
    },
    {
      kind: 'list',
      items: [
        '**macOS:** sessions load a small interpose library through `DYLD_INSERT_LIBRARIES`.',
        '**Linux:** each pane runs under a seccomp supervisor of about 1 MB that handles `connect`, `bind` and `getsockname` for every program, Go and static binaries included. It needs Linux 5.9 or later.',
        '**Fallback:** where supervision is blocked (Yama `ptrace_scope` 2 or higher, or a container\'s default seccomp profile), sax warns and falls back to `LD_PRELOAD`, which covers libc programs only.',
        '**DNS:** the gateway runs a per-router DNS stub for programs that do their own DNS.',
        '**The gateway** (the `vnet-gateway` session, started automatically) serves each HTTP route by hostname at `http://<host>.localhost:7480`, and on port 80 once `sax net register` has pointed the system resolver at it for a domain.',
      ],
    },
    {
      kind: 'p',
      text:
        'The library and the supervisor are compiled once with the system C compiler. Limits: TCP only, not on Windows, and on macOS Apple\'s own binaries (such as `/usr/bin/curl`) bypass the library. See [Virtual networks](/guide/vnet-overview).',
    },

    { kind: 'h2', text: 'Modules' },
    {
      kind: 'p',
      text:
        'The core binary knows every command and which module has it. When you run a command, the core finds that module: built in (as with `go install`), in `~/.sax/modules`, or in `/usr/libexec/sax` from the Linux packages. Modules always have the same version as the core. See [Modules](/guide/modules).',
    },

    { kind: 'h2', text: 'Updates and signatures' },
    {
      kind: 'list',
      items: [
        'sax checks for a new release once a day in the background and prints a notice when one is out.',
        'Each release publishes `modules.json` with an ed25519 signature. sax verifies it with the release keys it was built with, then checks each downloaded module\'s size and sha256 against it.',
        'The Mac pkg is checked against the release\'s signed `packages.json`, must be signed by the same Developer ID team and notarized, and is installed with `sudo installer`.',
        'Installs from Homebrew or a Linux package are not self-updated: sax tells you the `brew`, `apt` or `dnf` command instead.',
        'The Linux release assets are listed in `SHA256SUMS`, which catches a corrupt download but is not signed itself.',
      ],
    },
  ],
};
