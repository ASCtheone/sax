import { Page } from '../types';

export const installation: Page = {
  slug: 'installation',
  title: 'Installation',
  summary: 'Every way to install sax on a laptop or a Linux server, then add modules and check that it works.',
  blocks: [
    {
      kind: 'p',
      text:
        'Every install gives you the small sax **core**: `sax` itself, plus the short names `sxp`, `sxcm` and `sxvm`. You then add the [modules](/guide/modules) you use. On a laptop, the one-liner or the Mac installer is the quickest start. On a Linux server, use the engine tarball or the deb and rpm packages further down this page.',
    },

    { kind: 'h2', text: 'On your machine' },
    { kind: 'h3', text: 'Linux and macOS one-liner' },
    { kind: 'p', text: 'Downloads the latest release and puts `sax` on your PATH.' },
    { kind: 'code', lang: 'bash', code: 'curl -fsSL https://hexl.io/fx/l-sax | bash' },
    { kind: 'h3', text: 'Windows (PowerShell)' },
    {
      kind: 'p',
      text: 'On Windows you get terminal sessions, the scripting API and the MCP server. Virtual networks are not available on Windows.',
    },
    { kind: 'code', lang: 'powershell', code: 'irm https://hexl.io/fx/w-sax | iex' },

    { kind: 'h3', text: 'Mac installer (.pkg)' },
    {
      kind: 'p',
      text:
        'Download `sax-<version>-darwin-arm64.pkg` (Apple silicon) or `sax-<version>-darwin-amd64.pkg` (Intel) from [the latest release](https://github.com/ASCtheone/sax/releases/latest) and open it. The pkg is signed with a Developer ID, notarized and stapled, and it installs only on the architecture it was built for.',
    },
    {
      kind: 'list',
      items: [
        'It installs the sax core and `ss` (the sax shell) under `/usr/local/sax`.',
        'It links `sax`, `ss`, `sxp`, `sxcm` and `sxvm` into `/usr/local/bin`.',
        'It keeps to its own prefix, so it never changes the owner of `/usr/local/bin`, which Homebrew owns on Intel Macs.',
        'On Apple silicon it also carries the container machine: the `sax-machine` helper, `sax-build` and the machine initrd with this version of the engine.',
      ],
    },
    {
      kind: 'p',
      text:
        'A pkg install updates itself. `sax update` (or `sxp -i`) downloads the new pkg, checks it against the release\'s signed `packages.json`, checks that it is signed by the same Developer ID team and notarized, installs it with `sudo installer` (it asks for your password), then updates your modules.',
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'Coming from sax 1.16',
      text: 'sax 1.16 cannot update itself through the pkg yet. Install the 1.17 pkg (or newer) by hand once; from then on `sax update` works.',
    },
    {
      kind: 'p',
      text: 'To remove a pkg install:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sudo rm -f /usr/local/bin/{sax,ss,sxp,sxcm,sxvm}
sudo rm -rf /usr/local/sax
sudo pkgutil --forget io.github.asctheone.sax`,
    },

    { kind: 'h3', text: 'Homebrew (macOS and Linux)' },
    {
      kind: 'code',
      lang: 'bash',
      code: `brew install tekcore-technologie/tap/sax   # sax
brew install tekcore-technologie/tap/ss    # the sax shell`,
    },
    {
      kind: 'p',
      text:
        'Update with `brew upgrade sax ss && sxp -i`. `sax update` is disabled for Homebrew installs: it tells you to run `brew upgrade sax` instead, so brew\'s records stay correct. Add `--HEAD` to `brew install` to build the core from source.',
    },

    { kind: 'h3', text: 'Manual download' },
    {
      kind: 'p',
      text: 'Download the binary for your platform from [Releases](https://github.com/ASCtheone/sax/releases) and put it on your PATH.',
    },

    { kind: 'h3', text: 'From source' },
    {
      kind: 'p',
      text: '`go install` builds sax with every module built in, so you do not need `sxp -i` afterwards.',
    },
    { kind: 'code', lang: 'bash', code: 'go install github.com/asc/sax@latest' },

    { kind: 'h2', text: 'On a Linux server' },
    {
      kind: 'p',
      text:
        'On Linux, the container engine runs on the host itself, with no VM: the sax engine (a Docker API) and its BuildKit run as systemd services on the system containerd. Every release from v1.19.0 on carries, for `amd64` and `arm64`, the engine tarball `sax-engine-linux-<arch>.tar.gz` (with `install.sh`), the `sax`, `sax-term` and `sax-cm` debs and rpms, and a `SHA256SUMS` file that lists them all.',
    },
    {
      kind: 'p',
      text:
        'You need systemd, containerd and iptables: `sudo apt install containerd iptables` or `sudo dnf install containerd iptables`. Docker can stay installed: sax keeps its own containerd namespace (`sax`), its own bridge (`sax0`), networks that avoid the host\'s, and sockets under `/run/sax`.',
    },

    { kind: 'h3', text: 'Tarball with install.sh' },
    {
      kind: 'p',
      text: 'The tarball installs everything into `/usr/local` in one go: the core, the term and cm modules and the engine services.',
    },
    {
      kind: 'steps',
      items: [
        {
          title: 'Download the tarball and the checksums',
          text: '`uname -m` tells you the architecture: `x86_64` is `amd64`, `aarch64` is `arm64`.',
          lang: 'bash',
          code: `v=v1.19.1     # the release
arch=amd64    # or arm64
base=https://github.com/ASCtheone/sax/releases/download/$v
curl -fsSLO "$base/sax-engine-linux-$arch.tar.gz"
curl -fsSLO "$base/SHA256SUMS"`,
        },
        {
          title: 'Check the download',
          text: 'It must print `sax-engine-linux-<arch>.tar.gz: OK`.',
          lang: 'bash',
          code: 'sha256sum --ignore-missing -c SHA256SUMS',
        },
        {
          title: 'Unpack and install',
          text: '`install.sh` installs the files, then enables and starts the services.',
          lang: 'bash',
          code: `mkdir sax-engine && tar -xzf "sax-engine-linux-$arch.tar.gz" -C sax-engine --strip-components=1
sudo ./sax-engine/install.sh`,
        },
        {
          title: 'Join the sax group',
          text: 'Then log out and in again so the new group applies.',
          lang: 'bash',
          code: 'sudo usermod -aG sax "$USER"',
        },
        {
          title: 'Check the engine',
          lang: 'bash',
          code: 'sax cm machine status',
        },
      ],
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'What SHA256SUMS protects against',
      text: '`SHA256SUMS` is served by GitHub over HTTPS next to the files and is not signed itself. It catches a corrupt download, not a tampered release.',
    },
    {
      kind: 'table',
      head: ['Path', 'What'],
      rows: [
        ['`/usr/local/bin/sax`, `/usr/local/bin/sax-build`', 'the CLI and the build client'],
        ['`/usr/local/libexec/sax/`', '`sax-engine`, `buildkitd` and the `cni/` plugins'],
        ['`/etc/systemd/system/`', '`sax-engine.service`, `sax-buildkitd.service`, `sax-monitor.service` (installed, not enabled) and `sax-alert@.service`'],
        ['`/var/lib/sax`', 'state: images, containers, volumes'],
        ['`/run/sax`', 'sockets, such as `/run/sax/engine.sock`'],
      ],
    },

    { kind: 'h3', text: 'deb or rpm packages' },
    {
      kind: 'p',
      text:
        'The packages install into `/usr` and are upgraded by your package manager. Their file names carry the version without the `v`. Debian and Ubuntu use `amd64` or `arm64`; Fedora and RHEL use `x86_64` or `aarch64`.',
    },
    {
      kind: 'code',
      lang: 'bash',
      title: 'Debian, Ubuntu',
      code: `v=1.19.1
base=https://github.com/ASCtheone/sax/releases/download/v$v
curl -fsSLO "$base/SHA256SUMS"
for p in sax sax-term sax-cm; do curl -fsSLO "$base/\${p}_\${v}_amd64.deb"; done
sha256sum --ignore-missing -c SHA256SUMS
sudo apt install ./sax_\${v}_amd64.deb ./sax-term_\${v}_amd64.deb ./sax-cm_\${v}_amd64.deb`,
    },
    {
      kind: 'code',
      lang: 'bash',
      title: 'Fedora, RHEL',
      code: `v=1.19.1
base=https://github.com/ASCtheone/sax/releases/download/v$v
curl -fsSLO "$base/SHA256SUMS"
for p in sax sax-term sax-cm; do curl -fsSLO "$base/$p-$v-1.x86_64.rpm"; done
sha256sum --ignore-missing -c SHA256SUMS
sudo dnf install ./sax-$v-1.x86_64.rpm ./sax-term-$v-1.x86_64.rpm ./sax-cm-$v-1.x86_64.rpm`,
    },
    {
      kind: 'p',
      text:
        'Then run `sudo usermod -aG sax "$USER"` and log in again, as with the tarball. The packages are split like the modules: `sax` (the core), `sax-term`, `sax-cm` and `sax-vm`. The `sax-vm` packages are not in the release assets yet. See [Modules](/guide/modules) for what each one holds.',
    },

    { kind: 'h3', text: 'The sax group' },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'The sax group is equivalent to root',
      text: 'Like Docker\'s `docker` group, members of `sax` can start privileged containers and mount any host path. Add only users you would give sudo. If you want an engine without root, see the rootless setup in [The container engine](/guide/container-engine).',
    },

    { kind: 'h3', text: 'Upgrade and uninstall' },
    {
      kind: 'list',
      items: [
        '**Tarball upgrade:** repeat the steps with the new release. `install.sh` replaces the files and restarts the services. Containers keep running and published ports stay open while the engine restarts.',
        '**Package upgrade:** install the new debs or rpms with `apt` or `dnf`. `sax update` tells you which command to run.',
        '**Roll back:** run `install.sh` from the previous release\'s tarball.',
        '**Tarball uninstall:** `sudo ./sax-engine/install.sh --uninstall`. Add `--purge` to also delete `/var/lib/sax`.',
      ],
    },

    { kind: 'h2', text: 'Install modules' },
    {
      kind: 'p',
      text:
        'The release binaries, the Mac pkg and Homebrew install only the core. Add what you need with `sxp -i` (short for `sax plugin install`). The Linux tarball and `go install` already include every module.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sxp -i term    # sessions, sax net, sax cmm, sax mcp
sxp -i cm      # the container engine, machines, builds, sandboxes
sxp -i vm      # the saxvm micro-VM runtime
sxp            # what is installed, and the latest release`,
    },
    {
      kind: 'p',
      text: 'You can also skip this step: a command whose module is missing asks whether to install it.',
    },

    { kind: 'h2', text: 'Check that it works' },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax --version             # the core's version
sxp                       # each module: installed and latest version
sax cm machine status     # Linux: whether the engine and BuildKit run; macOS: the machine`,
    },
    {
      kind: 'p',
      text: 'Next, take the [quick start](/guide/quick-start) tour.',
    },
  ],
};
