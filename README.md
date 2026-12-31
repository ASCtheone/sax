# SAX

A terminal multiplexer with client-server architecture, written in Go. Like GNU Screen and tmux, but simpler.

Sessions persist in the background. Detach, close the terminal, come back later and reattach. All your shells and processes keep running.

## Install

**Linux / macOS** (one-liner):

```bash
curl -fsSL https://hexl.io/fx/l-sax | bash
```

**Windows** (PowerShell):

```powershell
irm https://hexl.io/fx/w-sax | iex
```

**Mac installer**: download `sax-<version>-darwin-arm64.pkg` (Apple silicon) or `-amd64.pkg` (Intel) from [Releases](https://github.com/ASCtheone/sax/releases/latest) and open it. It is signed and notarized, and installs the sax core and `ss` under `/usr/local/sax`, with `sax`, `ss`, `sxp`, `sxcm` and `sxvm` linked into `/usr/local/bin`. It updates itself: `sax update` (or `sxp -i`) downloads the new pkg, checks it against the release's signed `packages.json` and that it is signed by the same Developer ID team and notarized, and installs it with `sudo installer` (it asks for your password), then updates the modules. sax 1.16 can't do that yet: install the 1.17 pkg by hand once.

**Homebrew** (macOS / Linux):

```bash
brew install tekcore-technologie/tap/sax   # sax
brew install tekcore-technologie/tap/ss    # the sax shell
```

Update with `brew upgrade sax ss && sxp -i` (`sax update` is disabled for Homebrew installs). Add `--HEAD` to build the core from source.

Every install gives you the sax **core**. Then install the [modules](#modules) you use, e.g. `sxp -i term` for the terminal multiplexer.

**Manual**: Download the latest binary from [Releases](https://github.com/ASCtheone/sax/releases) and add it to your PATH.

**From source**:

```bash
go install github.com/asc/sax@latest
```

## Quick Start

```bash
sax                        # interactive session picker (creates "default" if none exist)
sax -ca work               # create session "work" and attach
# ... do stuff ...
# Ctrl+S d                 # detach (session keeps running)
sax -a work                # reattach later
```

## Usage

```
sax                          interactive session picker
sax -a <name>                attach to session
sax -c <name>                create session (detached)
sax -ca <name>               create + attach
sax -x <name> <command...>   run command in new session (detached)
sax -xa <name> <command...>  run command + attach
sax -l, --list               list active sessions
sax --kill <name>            kill a session
sax --kill-all               kill all sessions
sax update                   update to latest release
sax --version, -v            show version
```

## Keybindings

All commands use the prefix **Ctrl+S**, then a command key.

### Tabs

| Key | Action |
|-----|--------|
| `c` | New tab |
| `n` / `p` | Next / Previous tab |
| `1`-`9` | Go to tab N |
| `X` | Close tab |
| `"` | Window list |

### Panes

| Key | Action |
|-----|--------|
| `v` or `\|` | Split vertical |
| `s` or `-` | Split horizontal |
| `h/j/k/l` | Navigate panes (vim-style) |
| `x` | Close pane |
| `z` | Zoom/unzoom pane |

### Session

| Key | Action |
|-----|--------|
| `d` | Detach |
| `[` | Enter copy/scrollback mode |
| `]` | Paste from copy buffer |
| `H` | Toggle pane logging |
| `Ctrl+x` | Lock session |
| `M` | Monitor activity |
| `_` | Monitor silence |
| `?` | Toggle command panel |

### Copy Mode

Enter with `Ctrl+S [`. Navigate with vim keys:

| Key | Action |
|-----|--------|
| `h/j/k/l` | Move cursor |
| `Ctrl+F/B` | Page down/up |
| `g` / `G` | Top / Bottom |
| `Space` | Set mark |
| `y` | Yank selection |
| `/` | Search |
| `q` / `Esc` | Exit copy mode |

## Configuration (`~/.saxrc`)

SAX reads a zsh-flavored config file on startup. It's a simple line-based DSL —
configure your shell, theme, environment, keybindings, and startup layout.

**Location** (first match wins):

1. `$SAXRC` if set
2. `~/.saxrc`
3. `<config-dir>/saxrc` (`%APPDATA%\sax\saxrc` on Windows, `~/.sax/saxrc` elsewhere)

A missing file is fine — defaults apply. Malformed lines are skipped with a
warning (logged to the session log), never a crash.

### Example

```sh
# Options
set shell zsh                 # default shell for new panes
set prefix C-a                # prefix key (default C-s). C=ctrl M=alt S=shift
set theme tokyo-night         # neon-blue | gruvbox | catppuccin-mocha | tokyo-night
set theme.accent #ff9e64      # override individual theme colors
set history-limit 10000       # scrollback lines per pane
set default-dir ~/code        # cwd for new sessions when --dir is not given

# Environment — injected into every pane
setenv EDITOR nvim
export PAGER=less

# Keybindings (in prefix mode)
bind | split-v
bind - split-h
# unbind '"'                  # remove a default binding

# Startup
run "split-v"                 # build a layout when a session is created
hook new-pane "echo welcome"  # shell command typed into every new pane
```

A fully commented example lives in [`examples/saxrc`](examples/saxrc).

### Directives

| Directive | Purpose |
|-----------|---------|
| `set <key> <value>` | Options: `shell`, `prefix`, `theme`, `theme.<field>`, `history-limit`, `default-dir`, `mouse` |
| `setenv KEY value` / `export KEY=value` | Environment variables for spawned panes |
| `bind <key> <command>` / `unbind <key>` | Customize prefix-mode keybindings |
| `hook new-pane "<cmd>"` | Shell command typed into each new pane (like `.zshrc`) |
| `run "<cmd>"` | Layout command run at session start (`split-v`, `split-h`, `new-tab`, `select-tab N`) |
| `source <path>` | Include another `.saxrc` file |

**Bindable commands:** `new-tab` `next-tab` `prev-tab` `select-tab N` `close-tab`
`split-v` `split-h` `pane-left` `pane-right` `pane-up` `pane-down` `close-pane`
`zoom` `detach` `copy-mode` `paste` `window-list` `toggle-log` `lock`
`monitor-activity` `monitor-silence` `help`.

Key specs use `C-`/`M-`/`S-` modifier prefixes (e.g. `C-a`, `M-x`). Changes take
effect on newly created sessions.

## NX Workspace

SAX can discover and launch dev servers from NX monorepo workspaces.

```bash
sax nx                       # list projects with serve targets
sax nx serve                 # interactive picker
sax nx serve myapp           # serve a specific app
sax nx myapp                 # shorthand for above
sax nx stop myapp            # stop an app
sax nx stop                  # stop all NX sessions
```

SAX scans for `nx.json` and `project.json` files, finds targets named `serve`, `dev`, or `start`, and runs them as detached sessions named after the project.

## Claude Dev Container (cuc)

SAX can bring up the [cuc](https://github.com/ASCtheone/cuc) dev container and run
a **Claude Code instance inside it as a SAX session** — so the containerized
Claude gets detach/reattach plus the scripting/MCP API.

```bash
sax cuc up                   # build+start via compose, or pull ghcr.io/asctheone/cuc
sax cuc claude               # launch/attach Claude inside the container (session: cuc-claude)
sax cuc status               # container + session state as JSON
sax cuc down                 # stop the session and the container
```

`up` uses `docker compose` when a compose file is found nearby, otherwise pulls
and runs the published image. `claude` requires the container to be running.

## Virtual Networks (vnet)

Run several versions of the same app side by side — same ports, compose-style
names — with **no Docker, no VM and no sudo**. A *router* is a virtual network;
every session in it gets its own virtual IP, so `v1` and `v2` can both listen
on `:3200` and each resolves `api`, `db`, `bob.lan` to its own copies.

```yaml
# .sax.lan in your project: `sax net up` picks it up (or -f other-file)
router: v1                     # the network: sax -a v1, sax net logs v1 (never in a URL)
subnet: 10.12.12.0/24
domain: lan                    # optional (default lan): the domain of route hostnames
sessions:
  api: { cwd: ./api, cmd: "npm run start:dev" }
  web: { cwd: ./web, cmd: "ng serve" }
  db:  { cmd: "postgres -D ./data" }
  shop: { nx: shop }           # nx task: nx run shop:serve (or shop:serve:development)
  docs: { npm: docs:dev }      # npm script: npm run docs:dev
routes:                        # checked in order, first match wins
  - bob/api/* -> api:3200      # HTTP route on bob.lan (bob + domain), path forwarded unchanged
  - bob/*     -> web:4200
  - db:5432   -> db:5432       # TCP mapping on db.lan, no proxy
  - shop.test/* -> web:4200    # a full hostname is used as written
publish:
  - 15432 -> db:5432           # 127.0.0.1:15432 on the host
```

```bash
sax net up                   # start v1's apps (./.sax.lan) in session v1, one tab per app
                             #   Ctrl+S n/p or 1-9 switch tabs, Ctrl+S d detaches
                             #   each tab is a shell in that app's network with its cmd typed
                             #   in: Ctrl+C stops the app, Up+Enter starts it again
sax net up -f v2.lan -d      # another version, same ports, with domain: lan2 -> bob.lan2
sax -a v2                    # open v2's view later (all its apps as tabs)
sax -a v2.api                # or just one app: only its tab, tab keys do nothing
sax net ls                   # routers
sax net inspect v1           # sessions, IPs, rules, host URLs
sax net down v1              # stop v1's apps
sax --tail v1.api 20         # an app's output (its tab in session v1)
sax net logs v1              # every app's output, compose style: "api | ...", "web | ..."
sax net logs v1 api -f       # one app, following (-n N|all: backlog per app, default 100)
sax net restart v1 api       # kill api's whole process tree, start it fresh (file re-read)
sax net restart v1 -f        # every app, then follow their logs
sax net check                # validate ./.sax.lan (e.g. warns about rules that can never match)
```

```yaml
# ~/.sax.net: several projects in one file, each with the keys of a .sax.lan
projects:
  dev1:
    dir: ~/code/dev1           # base of relative cwds (default: the file's folder)
    sessions:
      api: { cwd: api, cmd: "npm run start:dev" }
      web: { cwd: web, cmd: "ng serve" }
    routes:
      - dev1.lan/api/* -> api:3200
      - dev1.lan/*     -> web:4200
  dev2:
    router: two                # default: the project name
    dir: ~/code/dev2
    sessions:
      api: { cmd: "go run ." }
```

```bash
sax net projects             # projects of ./.sax.lan and ~/.sax.net, and which are up
sax net up dev2              # start a project by name, from any folder
cd ~/code/dev1/api && sax net up   # no ./.sax.lan: the project whose dir contains this folder
sax net down dev2            # a project or router name
```

Or build `~/.sax.net` from the command line (comments you write in the file
are kept, and every edit is checked before it is saved):

```bash
cd ~/code/dev1 && sax net project add dev1 --domain lan     # dir: this folder
sax net project app add dev1 api --cmd "npm run start:dev" --cwd api \
    --port 3200 --route 'dev1.lan/api/*' --publish 13200    # app + route + host port
sax net project app add dev1 web --port 4200 --route 'dev1.lan/*' -- ng serve
sax net project app add dev1 shop --nx shop -- --port 4300   # one of --cmd, --nx, --npm
sax net project app set dev1 api --npm start:dev             # switch api to an npm script
sax net project route add dev1 'dev1.lan/auth/*' api:3200 --at 1
sax net project show dev1    # apps, routes, ports, URLs
sax net project app rm dev1 web   # also drops web's routes and ports
```

A local `./.sax.lan` wins over `~/.sax.net` (also for a project of the same
name), and any env file may use `projects:`.

Every project command works from any folder: `up`, `down`, `check`,
`logs`, `inspect` and `rm` take project names, and so do `sax -a`,
`--tail` and `--send` (`sax -a dev2.api`, even when dev2's router is named
`two`). A project from a folder's `.sax.lan` is found by name once it has
been brought up there.

```bash
sax net create lab --subnet 10.20.0.0/24 --domain lan
sax net map lab 'bob.lan/api/*' api:3200
sax net publish lab 15432 db:5432
sax -x api --net lab npm run dev          # any session can join a router
```

Inside a router, an app requesting `http://bob.lan/api/users` hits `api`,
and apps reach each other by name (`http://api:3200`). From your browser,
the `vnet-gateway` session (started automatically) serves each route by its
hostname alone; the router name is never part of a URL:

- `http://bob.lan.localhost:7480`: works out of the box.
- `http://bob.lan`, after a one-time `sax net register` (one sudo prompt;
  `sax net unregister` undoes it; `sax net register lan2` for another domain).

A hostname belongs to one running project, so two versions side by side use
different domains (`domain: lan` → `bob.lan`, `domain: lan2` → `bob.lan2`);
`sax net up` refuses a project whose hostnames a running one already serves.

Under the hood, `register` points the system resolver at the gateway for
`.lan` only: `/etc/resolver/lan` on macOS, a systemd-resolved drop-in on
Linux. The gateway then also listens on port 80. Until a domain is
registered, sax keeps printing the `.localhost` URLs.

On macOS, apps run by Apple's protected programs keep their network too:
`zsh`, `sh -c` scripts, `#!/usr/bin/env` scripts and `python3` (sax runs
the real Python of your Command Line Tools / Xcode instead of the
`/usr/bin/python3` stub).

Pages opened through the gateway get a small banner so each browser tab says
what it shows, e.g. `⎇ feat/login* · f0d5d61 · repo-login · v1 › web` (branch,
`*` when there are uncommitted changes, commit, worktree, router, app). Only
HTML page loads are touched; API calls, assets and hot reload are not.
Configure it in `.sax.lan`:

```yaml
banner: false                                   # off
banner: "{branch}{dirty} · {worktree} · {app}"  # your text in the default pill
banner: {html: '<div class="mine">{branch}</div>'}  # an HTML snippet
banner: {file: ./banner.html}                   # a full HTML file (re-read on change)
```

Placeholders: `{branch}` `{commit}` `{dirty}` `{worktree}` `{worktree_path}`
`{router}` `{app}` `{host}` `{ip}` `{dir}`.

The MCP server exposes the same through `sax_net_*` tools and a `net`
parameter on `sax_exec`.

How it works: virtual addresses are mapped to real loopback sockets, so it
needs neither root nor network namespaces.

- **macOS:** sessions load a small interpose library (`DYLD_INSERT_LIBRARIES`).
- **Linux:** each pane runs under a ~1 MB seccomp supervisor that handles
  `connect`/`bind`/`getsockname` for every program, Go and static binaries
  included. The gateway runs a per-router DNS stub for programs that do
  their own DNS.
- Where supervision is blocked (Yama `ptrace_scope` ≥ 2, or a container's
  default seccomp profile), sax warns and falls back to `LD_PRELOAD`, which
  covers libc programs only.

Both pieces are compiled once with the system C compiler
(`xcode-select --install` / `apt install build-essential` if missing; Linux
5.9+ for the supervisor).

Limits: TCP only, and not available on Windows. On macOS, Apple's own
binaries (e.g. `/usr/bin/curl`) bypass the library; Homebrew/nvm builds and Go
binaries work.

## Agent / Scripting API

Programmatic access for CI, scripts, and AI agents:

```bash
sax --tail <name> [n]        # last N lines from active pane (default 10)
sax --send <name> <text>     # send text to active pane
sax --status <name>          # session status as JSON
```

Examples:

```bash
# Start a dev server and check its output
sax -x api node server.js
sax --tail api 20

# Send a command to a running session
sax --send api "npm test\n"

# Get structured session info
sax --status api
```

## MCP Server

SAX includes a built-in [Model Context Protocol](https://modelcontextprotocol.io) server, letting AI agents manage terminal sessions programmatically.

Start the MCP server:

```bash
sax mcp
```

### Configuration

Add to your Claude Code config (`~/.claude.json`):

```json
{
  "mcpServers": {
    "sax": {
      "command": "sax",
      "args": ["mcp"],
      "type": "stdio"
    }
  }
}
```

### Available Tools

| Tool | Description |
|------|-------------|
| `sax_list_sessions` | List all active sessions with status, clients, ports, and PIDs |
| `sax_create_session` | Create a new background terminal session |
| `sax_kill_session` | Kill a session by name |
| `sax_kill_all` | Kill all running sessions |
| `sax_tail` | Get the last N lines from a session's active pane |
| `sax_send` | Send text or keystrokes to a session (`\n` for Enter) |
| `sax_status` | Get detailed session status as JSON |
| `sax_exec` | Run a command in a new background session |
| `sax_launch` | Launch a GUI/desktop app (no PTY) with process tracking |
| `sax_nx_list` | List NX workspace projects with serve targets |
| `sax_nx_serve` | Start an NX project's serve target as a session |
| `sax_nx_stop` | Stop a running NX session (or all) |
| `sax_cuc_up` | Build/start the cuc dev container (compose or pull image) |
| `sax_cuc_claude` | Launch Claude inside the cuc container as a session |
| `sax_cuc_down` | Stop the cuc container and its Claude session |
| `sax_cuc_status` | Report cuc container + session state as JSON |
| `k_get`, `k_apply`, `k_delete` | Read and change a sax k cluster's objects (by name or selector) |
| `k_logs`, `k_exec` | A pod's last log lines; run a command in a pod (bounded output) |
| `k_status` | Cluster health: nodes, pods by phase, and problems (NotReady, CrashLoopBackOff, OOMKilled, Pending, failed Jobs) |

### Examples

An AI agent can use these tools to:

```
# Start a dev server and monitor it
sax_exec(name="api", command="node server.js")
sax_tail(name="api", lines=20)

# Send a command to a running session
sax_send(name="api", text="npm test\n")

# Launch a desktop app
sax_launch(name="myapp", command="/path/to/myapp")

# Check what's running
sax_list_sessions()

# Manage NX monorepo services
sax_nx_list()
sax_nx_serve(app="frontend")
sax_nx_stop(app="frontend")
```

## Updating

SAX checks for updates once daily in the background and prints a notice to stderr if a new version is available. To update:

```bash
sax update
```

To check the current version:

```bash
sax --version
```

## Modules

sax is built from modules: **term** (sessions, `sax mcp`, nx, cuc, `sax net`, `sax cmm`), **cm** (`sax cm`: machines, builds, sandboxes; on Apple silicon it brings the container machine) and **vm** (the saxvm runtime). The release binaries, the Mac pkg and Homebrew install only the core, and you add the modules you use. On Linux the deb/rpm packages are split the same way (`sax`, `sax-term`, `sax-cm`, `sax-vm`; see [packaging/linux](packaging/linux/README.md)); the Linux tarball installs the core with every module, and `go install` builds sax with every module built in.

```bash
sxp            # each module: installed version, latest release (same as: sax plugin)
sxp -i cm      # install a module into ~/.sax/modules, or update it
sxp -i         # update sax and every installed module
```

Modules move in lockstep with sax: `sxp -i` updates sax itself first when a newer release is out (or says which `brew`, `apt` or `dnf` command does), then installs the modules at its version. Every download is checked against the release's signed `modules.json`. A command whose module is missing asks to install it. `sax help` works without any module: it lists every command and the module it comes from (with term installed, it is term's full help). A word that isn't a command shows that help, with the closest command: `sax pluggin` says `did you mean "plugin"?`.

### Agent images

`sax cm image new` asks what you want (a name, a base, the version managers, languages and their versions, tools, agent CLIs) and builds it. `sax cm image` builds a development environment for agents from that recipe (`sax-image.yaml`): a base, a version-manager style (`native`: nvm, uv, rustup; `mise`; or `native-pyenv`), and the languages (Node, TypeScript, Python, Go, Rust, Java, Ruby, Bun, Deno, PHP, .NET, Zig), tools (clang, Playwright with Chromium, gh, ripgrep, ...) and agent CLIs (Claude Code, Codex, Gemini, Copilot) you pick. `sax cm image catalog` lists them. The image runs as a microVM sandbox:

```sh
sax cm image build -f images/full-native.yaml     # sax-agent/full
sax cm sandbox run --vm --allow-preset image sax-agent/full claude
```

Prebuilt images, rebuilt every week with updated packages, for amd64 and arm64: `ghcr.io/asctheone/sax-agent:base`, `node`, `python`, `full`, `full-mise` and `full-pyenv` (each also dated, `full-2026-12-21`). `sax cm sandbox run` pulls them:

```sh
sax cm sandbox run --vm --allow-preset image ghcr.io/asctheone/sax-agent:full claude
```

`sax cm image build --platform linux/amd64,linux/arm64 --push -t REGISTRY/NAME:TAG` publishes your own, with an SBOM and provenance.

`--allow-preset image` opens the network hosts the image's tools need (npm, PyPI, the agents' APIs), read from the label the build sets. Agents reach the same through the MCP tools `sax_cm_image_catalog`, `sax_cm_image_dockerfile` and `sax_cm_image_build`.

`sax cm image dockerfile` prints the Dockerfile a recipe makes. Every build ends by running each component's check, so an image is tagged only when everything in it works.

### Short names and short forms

Each module command has a short name, and its commands have short forms. Every command works both ways, and help and error messages name it the way you typed it: `sxcm help` shows `usage: sxcm build ...`, while `sax cm help` shows `usage: sax cm build ...`.

| Command | Short name | Short forms |
|---|---|---|
| `sax plugin` | `sxp` | `ls` (list), `i` (install, also `-i`) |
| `sax cm` | `sxcm` | `b` (build), `ctx` (context), `sb` (sandbox), `m` (machine) |
| `sax cm machine` | `sxcm m` | `up` (start), `down` (stop), `st` (status), `sh` (ssh), `ls`, `rm`, `df` |
| `sax vm` | `sxvm` | `st` (status), `v` (version) |

```bash
sax cm machine status     # the long way
sxcm m st                 # the same
sax plugin install cm     # = sxp i cm = sxp -i cm
sxvm v                    # = sax vm version
```

See [docs/plan/sax-modules.md](docs/plan/sax-modules.md).

## Architecture

SAX uses a client-server model:

- **Server daemon** owns PTYs, sessions, terminal emulation, and rendering. It persists when clients disconnect.
- **Thin client** (bubbletea TUI) connects over IPC, sends keystrokes, and displays pre-rendered frames from the server.
- **IPC** uses Unix domain sockets on Linux/macOS and named pipes on Windows.

```
CLIENT                              SERVER (daemon)
+------------------+   IPC socket   +----------------------------+
| bubbletea TUI    |<---Frame------| renderer                   |
| View() = frame   |               |   tabbar + panes + borders |
| prefix mode FSM  |---KeyInput--->|   + statusbar              |
|                  |---Resize----->|                            |
|                  |---Command---->| session -> tabs -> panes   |
|                  |               |   pty + terminal emulator  |
+------------------+               +----------------------------+
```

## Platforms

- Linux (amd64, arm64)
- macOS (amd64, arm64)
- Windows (amd64)

## License

MIT
