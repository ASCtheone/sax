/** The install methods the home page offers, as tabs. */
export interface InstallMethod {
  readonly id: string;
  readonly label: string;
  readonly intro: string;
  readonly lang: string;
  readonly code: string;
  readonly note?: string;
}

export const INSTALL_METHODS: readonly InstallMethod[] = [
  {
    id: 'unix',
    label: 'macOS / Linux',
    intro: 'The one-liner installs the sax core. Add the modules you use afterwards.',
    lang: 'bash',
    code: `curl -fsSL https://hexl.io/fx/l-sax | bash
sxp -i term    # terminal sessions, sax net, sax cmm, sax mcp
sxp -i cm      # the container engine, machines, builds, sandboxes`,
  },
  {
    id: 'windows',
    label: 'Windows',
    intro: 'From PowerShell. Terminal sessions, the scripting API and the MCP server work on Windows.',
    lang: 'powershell',
    code: `irm https://hexl.io/fx/w-sax | iex
sxp -i term`,
  },
  {
    id: 'brew',
    label: 'Homebrew',
    intro: 'On macOS or Linux. Homebrew owns updates, so `sax update` is turned off for this install.',
    lang: 'bash',
    code: `brew install tekcore-technologie/tap/sax   # sax
brew install tekcore-technologie/tap/ss    # the sax shell
brew upgrade sax ss && sxp -i              # later: update sax and its modules`,
  },
  {
    id: 'pkg',
    label: 'Mac installer',
    intro:
      'Download the signed and notarized pkg for your Mac from the latest release and open it. It installs under /usr/local/sax and updates itself with `sax update`.',
    lang: 'text',
    code: `sax-<version>-darwin-arm64.pkg    # Apple silicon
sax-<version>-darwin-amd64.pkg    # Intel`,
    note: 'Releases: github.com/ASCtheone/sax/releases/latest',
  },
  {
    id: 'server',
    label: 'Linux server',
    intro:
      'The engine tarball installs the core, every module and the systemd services. It needs systemd, containerd and iptables.',
    lang: 'bash',
    code: `v=v1.19.1
arch=amd64    # or arm64
base=https://github.com/ASCtheone/sax/releases/download/$v
curl -fsSLO "$base/sax-engine-linux-$arch.tar.gz"
curl -fsSLO "$base/SHA256SUMS"
sha256sum --ignore-missing -c SHA256SUMS
mkdir sax-engine && tar -xzf "sax-engine-linux-$arch.tar.gz" -C sax-engine --strip-components=1
sudo ./sax-engine/install.sh
sudo usermod -aG sax "$USER"     # then log in again`,
  },
  {
    id: 'packages',
    label: 'deb / rpm',
    intro: 'Four packages at the same version: sax (core), sax-term, sax-cm and sax-vm. Upgrades go through your package manager.',
    lang: 'bash',
    code: `v=1.19.1
base=https://github.com/ASCtheone/sax/releases/download/v$v
# Debian, Ubuntu
for p in sax sax-term sax-cm; do curl -fsSLO "$base/\${p}_\${v}_amd64.deb"; done
sudo apt install ./sax_\${v}_amd64.deb ./sax-term_\${v}_amd64.deb ./sax-cm_\${v}_amd64.deb
# Fedora, RHEL
for p in sax sax-term sax-cm; do curl -fsSLO "$base/$p-$v-1.x86_64.rpm"; done
sudo dnf install ./sax-$v-1.x86_64.rpm ./sax-term-$v-1.x86_64.rpm ./sax-cm-$v-1.x86_64.rpm`,
  },
  {
    id: 'source',
    label: 'From source',
    intro: 'With Go installed. A source build has every module built in.',
    lang: 'bash',
    code: `go install github.com/asc/sax@latest`,
  },
];
