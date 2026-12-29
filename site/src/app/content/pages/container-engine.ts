import { Page } from '../types';

export const containerEngine: Page = {
  slug: 'container-engine',
  title: 'The container engine',
  summary: 'The sax engine: a Docker API on containerd, in a fast Linux VM on macOS and as systemd services on Linux.',
  blocks: [
    {
      kind: 'p',
      text:
        'sax ships its own container engine. It serves the **Docker Engine API** on top of **containerd**, so the `docker` CLI, `docker compose` and the tools built on them talk to it as they would to Docker. Builds run on BuildKit next to it. Where the engine runs depends on your OS: on macOS it lives in a sax machine, a small Linux VM; on Linux it runs on the host itself.',
    },
    { kind: 'h2', text: 'What the engine is' },
    {
      kind: 'list',
      items: [
        '**A Docker API server.** It speaks API version 1.57 (minimum 1.44), like Docker Engine 29. Errors use Docker\'s own format, so clients show them as usual.',
        '**On containerd.** Everything sax owns lives in one containerd namespace, `sax`.',
        '**With BuildKit.** `sax cm build`, `docker build` and `docker compose build` run on the machine\'s BuildKit. See [Docker CLI, contexts and builds](/guide/docker-cli).',
        '**Next to Docker, not instead of it.** On Linux, sax keeps its own namespace (`sax`), bridge (`sax0`), networks that avoid the host\'s, and sockets under `/run/sax`. Docker can stay installed.',
      ],
    },
    {
      kind: 'table',
      head: ['', 'macOS', 'Linux'],
      rows: [
        ['Where containers run', 'In a sax machine (a Linux VM)', 'On the host'],
        ['How it starts', '`sax cm machine start`', 'systemd: `sax-engine` and `sax-buildkitd`'],
        ['Docker API socket', '`~/.sax/machines/<name>/docker.sock`', '`/run/sax/engine.sock`'],
        ['Who may use it', 'Your user', 'Members of the `sax` group'],
      ],
    },
    { kind: 'h2', text: 'macOS: sax machines' },
    {
      kind: 'p',
      text:
        'On a Mac, containers run in a **sax machine**: a Linux VM built on Apple\'s Virtualization framework. The machine runs containerd, BuildKit and the sax engine, and forwards their sockets to your Mac. The VM keeps running after the `sax` command that started it exits.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm machine start            # start the default machine
sax cm run --rm alpine echo hi  # run a container on it`,
    },
    {
      kind: 'p',
      text:
        'Start to ready takes about **0.8 s** on an M-series Mac with 4 vCPUs and 4 GiB, including containerd and BuildKit.',
    },
    { kind: 'h3', text: 'Machine commands' },
    {
      kind: 'p',
      text: 'Every command takes an optional machine name. Without one, it uses the machine called `default`.',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm machine start [name] [--cpus N] [--mem MiB] [--disk GiB] [--no-home]`', 'Start a machine, creating it the first time. Prints the socket paths when it is ready.'],
        ['`sax cm machine stop [name]`', 'Power the guest off cleanly. The helper is killed after 15 s if it hangs.'],
        ['`sax cm machine status [name] [--json]`', 'Running or stopped, PID, uptime, boot time, CPUs, memory, sockets and shares.'],
        ['`sax cm machine ls`', 'Every machine with its state, CPUs, memory and disk size.'],
        ['`sax cm machine ssh [name] [-- cmd args...]`', 'A login shell in the machine, or one command. The exit code is passed through.'],
        ['`sax cm machine df [name]`', 'How much of the sparse data disk is actually used on the Mac.'],
        ['`sax cm machine rm [name] [-f]`', 'Delete the machine and its data disk. `-f` stops it first.'],
      ],
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'Short forms',
      text: '`up` is `start`, `down` is `stop`, `st` is `status` and `sh` is `ssh`. `sxcm m st` is `sax cm machine status`.',
    },
    { kind: 'h3', text: 'Size and sharing' },
    {
      kind: 'list',
      items: [
        '`--cpus N`: virtual CPUs. The default is half the Mac\'s cores, at least 2 and at most 4.',
        '`--mem MiB`: memory. Default 4096.',
        '`--disk GiB`: the data disk. Default 64. It only applies when the data disk is created. The disk is a sparse file, so it takes only the space you use.',
        '`--no-home`: do not share `$HOME`. By default your home directory is shared into the machine **at the same path**, so bind mounts like `-v $PWD:/src` work as they read.',
      ],
    },
    {
      kind: 'p',
      text:
        'The settings are saved with the machine. The next `start` reuses them; flags you give override only what they name.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm machine start build --cpus 4 --mem 8192 --disk 128
sax cm machine ls
sax cm machine ssh build -- uname -a`,
    },
    { kind: 'h3', text: 'Where the state lives' },
    {
      kind: 'p',
      text: 'Each machine has its own directory, `~/.sax/machines/<name>/`:',
    },
    {
      kind: 'list',
      items: [
        '`config.json` and `data.img` (the sparse ext4 data disk, which holds images, containers and volumes).',
        'The logs `daemon.log`, `machine.log` and `console.log`.',
        'While it runs: `machine.json` (PID, boot time, sockets, shares), **`docker.sock`** (the engine\'s Docker API), `containerd.sock` and `buildkitd.sock`.',
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: 'DOCKER_HOST=unix://$HOME/.sax/machines/default/docker.sock docker version   # Server: sax engine',
    },
    { kind: 'h3', text: 'The guest image' },
    {
      kind: 'p',
      text:
        'The machine boots its own kernel and a read-only root filesystem with containerd, runc, BuildKit and the CNI plugins. When they are missing, `sax cm machine start` downloads them from the guest release pinned in your sax version and checks their sha256. A newer sax with a newer pin replaces only the files it downloaded itself.',
    },
    { kind: 'h3', text: 'Clock sync after sleep' },
    {
      kind: 'p',
      text:
        'The guest\'s clock stands still while the Mac sleeps. sax checks every 30 seconds: when the Mac has slept, and every 10 minutes regardless, it sets the guest\'s clock. A sync after sleep is retried until it works. Micro-VM containers inside the machine keep their own clock, so one that lives through a sleep has stale time until it restarts.',
    },
    { kind: 'h2', text: 'Linux: the engine as systemd services' },
    {
      kind: 'p',
      text:
        'On Linux there is no VM. The sax engine and its BuildKit run as the systemd services `sax-engine` and `sax-buildkitd` on the system containerd. The default machine *is* that engine, so `sax cmm`, `sax cm build` and `sax cm context` use it without any setup. See [Installation](/guide/installation) for the packages and the tarball.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sudo usermod -aG sax "$USER"     # then log in again
sax cm machine status            # is the engine (and BuildKit) running?
sax cm run --rm alpine echo hi   # run a container`,
    },
    {
      kind: 'list',
      items: [
        'Sockets live in `/run/sax`: the engine at `/run/sax/engine.sock`, BuildKit at `/run/sax/buildkit/buildkitd.sock`. `SAX_ENGINE_SOCK` and `SAX_BUILDKIT_SOCK` point sax elsewhere.',
        'State lives in `/var/lib/sax`.',
        '`sax cm machine start` and `stop` do nothing here: use `sudo systemctl start|stop sax-engine sax-buildkitd`. Other machine commands, apart from `status` and `ls`, say there is no machine VM on Linux.',
      ],
    },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'The sax group is root',
      text: 'Members of the `sax` group can start privileged containers and mount any host path, exactly like Docker\'s `docker` group. Add only users you would give sudo.',
    },
    {
      kind: 'p',
      text:
        'Published ports survive engine restarts: under systemd the engine keeps its listening sockets in the unit\'s descriptor store, so upgrades and restarts do not close them. This needs systemd 254 or later. See [Zero-downtime updates](/guide/compose-rollout).',
    },
    { kind: 'h2', text: 'Run and manage containers' },
    {
      kind: 'p',
      text:
        '`sax cm run` runs one container from an image, as `docker run` does, with no compose file and no docker CLI. It pulls a missing image with the login [sax cm login](/guide/compose#private-registries) saved for its registry. Attached, the output streams to your terminal and sax exits with the container\'s exit code; Ctrl-C stops it. Flags go before the image: what follows it is the command.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm run --rm hello-world
sax cm run --rm -it alpine sh                  # a shell
echo hi | sax cm run --rm -i alpine cat        # stdin
sax cm run -d --name web -p 8080:80 --restart unless-stopped nginx`,
    },
    {
      kind: 'table',
      head: ['Flag', 'What it does'],
      rows: [
        ['`-d`, `--detach`', 'Run in the background and print the container ID.'],
        ['`--rm`', 'Remove the container when it exits.'],
        ['`-i`, `-t` (`-it`)', 'Keep stdin open; give it a terminal.'],
        ['`--name NAME`', 'Name the container.'],
        ['`-p [[ip:]host:]container[/proto]`', 'Publish a port.'],
        ['`-e KEY=VALUE`', 'Set a variable; a bare `KEY` takes your shell\'s value.'],
        ['`-v SRC:DST[:ro]`', 'Bind a path or a named volume.'],
        ['`-l KEY=VALUE`, `--network NET`', 'Add a label; join a network.'],
        ['`-u USER`, `-w DIR`, `--entrypoint CMD`', 'Run as a user, in a directory, with another entrypoint (`""` for none).'],
        ['`--restart POLICY`', '`no`, `always`, `unless-stopped` or `on-failure[:N]`.'],
        ['`--pull POLICY`', '`missing` (default), `always` or `never`.'],
        ['`--runtime R`, `--isolation vm`', 'Run with another runtime; `vm` runs it in its own VM ([saxvm](/guide/saxvm)).'],
        ['`--machine NAME`', 'Run on another machine.'],
      ],
    },
    {
      kind: 'p',
      text:
        '`sax cm run` also takes `--runtime` and `--isolation vm`, for [saxvm](/guide/saxvm).',
    },
    {
      kind: 'p',
      text:
        'The rest of the docker CLI\'s everyday commands are there too, with docker\'s flags. Each takes `--machine NAME`.',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm ps [-a] [-q]`', 'List containers; `-a` includes stopped ones.'],
        ['`sax cm logs [-f] [-n N] [-t] [--since T] CONTAINER`', 'Its output; `-f` follows until Ctrl-C.'],
        ['`sax cm exec [-d] [-it] [-e K=V] [-u USER] [-w DIR] CONTAINER CMD...`', 'Run a command in a running container; `-it` for a shell.'],
        ['`sax cm stop [-t S]` / `start` / `restart [-t S]` CONTAINER...', 'Stop (SIGTERM, then SIGKILL after S seconds), start, restart.'],
        ['`sax cm kill [-s SIGNAL] CONTAINER...`', 'Send a signal (default SIGKILL).'],
        ['`sax cm rm [-f] [-v] CONTAINER...`', 'Remove; `-f` even running, `-v` with its anonymous volumes.'],
        ['`sax cm inspect CONTAINER|IMAGE...`', 'The engine\'s JSON.'],
        ['`sax cm images [-a] [-q]`', 'List images.'],
        ['`sax cm pull IMAGE...`', 'Pull, with the login `sax cm login` saved.'],
        ['`sax cm rmi [-f] IMAGE...`', 'Remove images.'],
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm run -d --name web -p 8080:80 nginx:alpine
sax cm ps
sax cm logs -f web
sax cm exec -it web sh
sax cm stop web && sax cm rm web`,
    },
    {
      kind: 'p',
      text:
        'For a long-running service, prefer a compose file and [sax cmm](/guide/compose): it keeps the settings in a file, and adds zero-downtime updates, backups and a systemd unit.',
    },
    { kind: 'h2', text: 'Rootless mode' },
    {
      kind: 'p',
      text:
        'Each user can also run their own engine, with no root and no `sax` group. containerd, BuildKit and the engine then run in a user namespace made by rootlesskit (shipped with sax), using the user\'s subordinate IDs.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `systemctl --user enable --now sax-rootless
export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/sax/engine.sock
export SAX_ENGINE_SOCK=$XDG_RUNTIME_DIR/sax/engine.sock         # sax cmm, sax cm
export SAX_BUILDKIT_SOCK=$XDG_RUNTIME_DIR/sax/buildkit/buildkitd.sock
sudo loginctl enable-linger $USER                               # optional: start at boot`,
    },
    { kind: 'h3', text: 'Requirements' },
    {
      kind: 'list',
      items: [
        '`newuidmap` and `newgidmap` (package `uidmap`, `shadow-utils` or `shadow`).',
        'Your user in `/etc/subuid` and `/etc/subgid` (`useradd` does this).',
        'The `ip` command.',
      ],
    },
    { kind: 'h3', text: 'Networking' },
    {
      kind: 'list',
      items: [
        'sax uses **slirp4netns** when it is installed (recommended). Otherwise it uses rootlesskit\'s built-in gvisor-tap-vsock, under which containers can reach services on the host\'s `127.0.0.1`.',
        '**pasta** only with `SAX_ROOTLESS_NET=pasta`. It forwards every bound port on all addresses, so `-p 127.0.0.1:...` is not loopback-only there.',
        'Published ports are opened on the host as your user, so ports below 1024 need `sysctl net.ipv4.ip_unprivileged_port_start`.',
      ],
    },
    { kind: 'h3', text: 'Good to know' },
    {
      kind: 'list',
      items: [
        'State lives in `~/.local/share/sax`. Stopping the unit stops your containers.',
        'Containers get no AppArmor profile (an unprivileged engine cannot load one). seccomp applies as usual.',
        'Removing the package leaves users\' running `sax-rootless` units up until they stop them.',
        'Published ports do not use the systemd descriptor store in rootless mode.',
      ],
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'AppArmor on Ubuntu 24.04 and later',
      text: 'On hosts that restrict unprivileged user namespaces, the installers load an AppArmor profile, `sax-rootlesskit`, that lets sax\'s rootlesskit create one. Like Ubuntu\'s own profile for its rootlesskit, this lets any local user get a user namespace through that binary. If no one on the host uses rootless mode, remove `/etc/apparmor.d/sax-rootlesskit` and unload it with `apparmor_parser -R`.',
    },
  ],
};
