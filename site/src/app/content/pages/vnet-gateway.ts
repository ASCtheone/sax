import { Page } from '../types';

export const vnetGateway: Page = {
  slug: 'vnet-gateway',
  title: 'Gateway, domains and banner',
  summary: 'Open virtual network apps in your browser, register domains, label pages, and build routers by hand.',
  blocks: [
    {
      kind: 'p',
      text:
        'Apps inside a router reach each other by name. Your browser lives outside the router, so sax runs a gateway that serves each HTTP route on the host. This page covers the gateway and its URLs, registering a domain, the page banner, how virtual networks work on each OS, and routers you build by hand.',
    },
    { kind: 'h2', text: 'The gateway' },
    {
      kind: 'p',
      text:
        'The `vnet-gateway` session starts automatically when you bring a project up. It serves each route by its **hostname alone**: the router name is never part of a URL. Out of the box, add `.localhost:7480` to the route’s hostname:',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `http://bob.lan.localhost:7480        # route bob/* in a router with domain lan
http://bob.lan2.localhost:7480       # the same route in another version, domain lan2`,
    },
    {
      kind: 'p',
      text:
        '`sax net inspect <router>` prints the URLs to open. You can also run the gateway yourself with `sax net gateway [--port N]`, but normally you do not need to.',
    },
    { kind: 'h2', text: 'Register a domain' },
    {
      kind: 'p',
      text:
        'To drop the `.localhost:7480` suffix and open `http://bob.lan` directly, register the domain once. It asks for sudo one time.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net register             # http://bob.lan in browsers (default domain: lan)
sax net register lan2        # another domain
sax net unregister           # undo it (also takes domain names)`,
    },
    {
      kind: 'p',
      text:
        '`register` points the system resolver at the gateway for that domain only. The gateway then also listens on port 80. Until a domain is registered, sax keeps printing the `.localhost` URLs.',
    },
    {
      kind: 'table',
      head: ['OS', 'What register changes'],
      rows: [
        ['macOS', 'Adds a resolver file, `/etc/resolver/lan` for the `lan` domain.'],
        ['Linux', 'Adds a systemd-resolved drop-in.'],
      ],
    },
    { kind: 'h2', text: 'Domains for parallel versions' },
    {
      kind: 'p',
      text:
        'A hostname belongs to one running project. To run two versions side by side, give them different domains: `domain: lan` serves `bob.lan`, `domain: lan2` serves `bob.lan2`. `sax net up` refuses a project whose hostnames a running one already serves, so you cannot end up with two apps fighting over one URL. If you use `sax net register`, register each domain you use.',
    },
    { kind: 'h2', text: 'The page banner' },
    {
      kind: 'p',
      text:
        'With several versions open, browser tabs look alike. Pages opened through the gateway get a small banner that says what they show, for example:',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `⎇ feat/login* · f0d5d61 · repo-login · v1 › web`,
    },
    {
      kind: 'p',
      text:
        'That is the branch, `*` when there are uncommitted changes, the commit, the worktree, the router and the app. Only HTML page loads are touched; API calls, assets and hot reload are not.',
    },
    { kind: 'h3', text: 'Configure it' },
    {
      kind: 'p',
      text: 'Set `banner` in `.sax.lan` to one of these forms:',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: '.sax.lan',
      code: `banner: false                                   # off
banner: "{branch}{dirty} · {worktree} · {app}"  # your text in the default pill
banner: {html: '<div class="mine">{branch}</div>'}  # an HTML snippet
banner: {file: ./banner.html}                   # a full HTML file (re-read on change)`,
    },
    { kind: 'h3', text: 'Placeholders' },
    {
      kind: 'table',
      head: ['Placeholder', 'Placeholder'],
      rows: [
        ['`{branch}`', '`{commit}`'],
        ['`{dirty}`', '`{worktree}`'],
        ['`{worktree_path}`', '`{router}`'],
        ['`{app}`', '`{host}`'],
        ['`{ip}`', '`{dir}`'],
      ],
    },
    { kind: 'h2', text: 'How it works' },
    {
      kind: 'p',
      text:
        'Virtual addresses are mapped to real loopback sockets. That is why it needs neither root nor network namespaces. What intercepts a program’s network calls depends on the OS.',
    },
    {
      kind: 'table',
      head: ['Platform', 'Mechanism'],
      rows: [
        ['macOS', 'Sessions load a small interpose library (`DYLD_INSERT_LIBRARIES`).'],
        ['Linux', 'Each pane runs under a ~1 MB seccomp supervisor that handles `connect`, `bind` and `getsockname` for every program, Go and static binaries included. The gateway runs a per-router DNS stub for programs that do their own DNS.'],
        ['Linux fallback', 'Where supervision is blocked (Yama `ptrace_scope` ≥ 2, or a container’s default seccomp profile), sax warns and falls back to `LD_PRELOAD`, which covers libc programs only.'],
      ],
    },
    {
      kind: 'p',
      text:
        'On macOS, apps run by Apple’s protected programs keep their network too: `zsh`, `sh -c` scripts, `#!/usr/bin/env` scripts and `python3`. For `python3`, sax runs the real Python of your Command Line Tools or Xcode instead of the `/usr/bin/python3` stub.',
    },
    { kind: 'h2', text: 'Requirements and limits' },
    {
      kind: 'list',
      items: [
        'Both the library and the supervisor are compiled once with the system C compiler. If it is missing, run `xcode-select --install` on macOS or `apt install build-essential` on Linux.',
        'The Linux supervisor needs Linux 5.9 or newer.',
        'TCP only.',
        'Not available on Windows.',
        'On macOS, Apple’s own binaries (such as `/usr/bin/curl`) bypass the library. Homebrew and nvm builds and Go binaries work.',
      ],
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'curl on macOS',
      text: 'If `curl` inside a router cannot reach an app by name, you are probably running `/usr/bin/curl`. Use a Homebrew build instead.',
    },
    { kind: 'h2', text: 'Ad-hoc routers' },
    {
      kind: 'p',
      text:
        'You do not need a file to use a router. Create one by hand, add rules and published ports, and put any session in it. This is handy for a quick experiment, or to add one more process to a running project.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net create lab --subnet 10.20.0.0/24 --domain lan
sax net map lab 'bob.lan/api/*' api:3200
sax net publish lab 15432 db:5432
sax -x api --net lab npm run dev          # any session can join a router`,
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax net create <router> [--subnet CIDR] [--domain D]`', 'Create a router.'],
        ['`sax net rm <router>`', 'Remove a router.'],
        ['`sax net map <router> <pattern> <target>`', 'Append a rule (first match wins).'],
        ['`sax net unmap <router> <pattern>`', 'Remove a rule.'],
        ['`sax net publish <router> <host-port> <target>`', 'Forward `127.0.0.1:<host-port>` into the router.'],
        ['`sax net unpublish <router> <host-port>`', 'Stop forwarding a host port.'],
        ['`sax -x <name> --net <router>[:<host>] [--ip A] <cmd...>`', 'Run a session inside a router. `:<host>` and `--ip` are optional.'],
      ],
    },
    {
      kind: 'p',
      text:
        'Agents do the same with `sax_net_map` and the `net` parameter of `sax_exec`. See [MCP server](/guide/mcp-server).',
    },
  ],
};
