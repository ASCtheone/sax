import { Page } from '../types';

export const vnetOverview: Page = {
  slug: 'vnet-overview',
  title: 'Virtual networks',
  summary: 'Run several versions of the same app side by side, on the same ports, with compose-style names.',
  blocks: [
    {
      kind: 'p',
      text:
        'Say you want `main` and a feature branch running at the same time. Both start an API on `:3200` and a web app on `:4200`, and both expect a database at `db`. Normally they clash. With sax virtual networks they do not, and you need **no Docker, no VM and no sudo**.',
    },
    { kind: 'h2', text: 'The idea' },
    {
      kind: 'list',
      items: [
        'A **router** is a virtual network. Each version of your app gets its own router, such as `v1` and `v2`.',
        'Every session in a router gets its **own virtual IP**. So `v1` and `v2` can both listen on `:3200`.',
        'Names resolve per router. Inside `v1`, `api`, `db` and `bob.lan` point to `v1`’s copies; inside `v2`, to `v2`’s.',
        'Apps reach each other by name, like in compose: `http://api:3200`.',
        '**Rules** route hostnames and paths to apps. An app in the router requesting `http://bob.lan/api/users` hits `api`.',
      ],
    },
    {
      kind: 'p',
      text:
        'Virtual addresses are mapped to real loopback sockets, so it needs neither root nor network namespaces. How that works per OS is on [Gateway, domains and banner](/guide/vnet-gateway).',
    },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'Platforms',
      text: 'Virtual networks work on Linux and macOS. They are TCP only and not available on Windows.',
    },
    { kind: 'h2', text: 'A .sax.lan file' },
    {
      kind: 'p',
      text:
        'Describe a version of your app in a `.sax.lan` file at the root of your project. `sax net up` picks it up from the current folder, or from another file with `-f`.',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: '.sax.lan',
      code: `router: v1                     # the network: sax -a v1, sax net logs v1 (never in a URL)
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
  - 15432 -> db:5432           # 127.0.0.1:15432 on the host`,
    },
    { kind: 'h3', text: 'Key by key' },
    {
      kind: 'table',
      head: ['Key', 'Meaning'],
      rows: [
        ['`router`', 'The network’s name. You use it with `sax -a v1` and `sax net logs v1`. It is never part of a URL.'],
        ['`subnet`', 'The range the apps’ virtual IPs come from.'],
        ['`domain`', 'Optional, default `lan`. The domain added to short route hostnames: `bob` becomes `bob.lan`.'],
        ['`sessions`', 'The apps, by name. Each one starts with exactly one of `cmd`, `nx`, `npm` or `cm`. Optional keys: `cwd` (its folder), `env` (a map of variables) and `ip` (a fixed virtual IP).'],
        ['`routes`', 'Rules that send traffic to apps, checked in order. See the Rules section below.'],
        ['`publish`', 'Host ports forwarded into the router: `15432 -> db:5432` makes the database reachable at `127.0.0.1:15432`.'],
        ['`banner`', 'Optional. The banner on pages opened through the gateway. See [Gateway, domains and banner](/guide/vnet-gateway).'],
      ],
    },
    { kind: 'h3', text: 'How an app starts' },
    {
      kind: 'table',
      head: ['Form', 'Runs'],
      rows: [
        ['`{ cmd: "npm run start:dev" }`', 'The shell command as written.'],
        ['`{ nx: shop }`', '`nx run shop:serve` (or `shop:serve:development`).'],
        ['`{ npm: docs:dev }`', '`npm run docs:dev`.'],
        ['`{ cm: db }`', 'Compose service `db` on the sax machine (`sax cmm`), showing its logs. `compose:` names the compose file.'],
      ],
    },
    { kind: 'h2', text: 'Start and stop' },
    {
      kind: 'p',
      text:
        '`sax net up` starts every app of `./.sax.lan` in one session named after the router, with **one tab per app**, and attaches to it. Add `-d` to stay detached.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net up                   # start v1's apps (./.sax.lan) in session v1 and attach
sax net up -f v2.lan -d      # another version, same ports, detached
sax net down v1              # stop v1's apps`,
    },
    { kind: 'h3', text: 'Tabs per app' },
    {
      kind: 'list',
      items: [
        '`Ctrl+S n` / `Ctrl+S p` or `Ctrl+S 1`-`9` switch between apps; `Ctrl+S d` detaches.',
        'Each tab is a shell inside that app’s network, with its command typed in. `Ctrl+C` stops the app; `Up` then `Enter` starts it again.',
        '`sax -a v2` opens all of `v2`’s apps as tabs. `sax -a v2.api` opens just one app: only its tab, and the tab keys do nothing.',
      ],
    },
    { kind: 'h2', text: 'Look inside' },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net ls                   # routers (also: plain "sax net")
sax net inspect v1           # sessions, IPs, rules, host URLs
sax --tail v1.api 20         # one app's output (its tab in session v1)`,
    },
    { kind: 'h3', text: 'Logs' },
    {
      kind: 'p',
      text:
        '`sax net logs` shows every app’s output compose style, each line prefixed with the app name. Pass app names to narrow it down, `-f` to follow, and `-n N` or `-n all` for the backlog per app (default 100). `--no-color` turns off colors.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net logs v1              # "api | ...", "web | ..."
sax net logs v1 api -f       # one app, following`,
    },
    { kind: 'h3', text: 'Restart' },
    {
      kind: 'p',
      text:
        '`sax net restart` kills an app’s whole process tree and starts it fresh, re-reading the file, so your edits apply. Without app names it restarts every app. `-f` follows their logs afterwards.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net restart v1 api       # restart api
sax net restart v1 -f        # every app, then follow their logs`,
    },
    { kind: 'h3', text: 'Check' },
    {
      kind: 'p',
      text:
        '`sax net check` validates `./.sax.lan` and `~/.sax.net` (or a file given with `-f`, or one project by name). For example, it warns about rules that can never match.',
    },
    { kind: 'code', lang: 'bash', code: 'sax net check' },
    { kind: 'h2', text: 'Rules' },
    {
      kind: 'p',
      text:
        'Routes are checked **in order, and the first match wins**. Put specific rules before general ones: `bob/api/*` must come before `bob/*`, or the API rule never matches. There are two kinds of rule.',
    },
    {
      kind: 'table',
      head: ['Rule', 'Kind', 'What it does'],
      rows: [
        ['`bob/api/* -> api:3200`', 'HTTP route', 'Requests to `bob.<domain>` under `/api/` go to `api` on port 3200. The path is forwarded unchanged.'],
        ['`bob.lan/api/* -> api:3200`', 'HTTP route', 'The same, with the hostname written out.'],
        ['`shop.test/* -> web:4200`', 'HTTP route', 'A full hostname is used as written.'],
        ['`db.lan:5432 -> db:5432`', 'TCP mapping', 'Connections to `db.lan:5432` go straight to `db:5432`. No proxy.'],
        ['`bob.lan -> api:3200`', 'TCP mapping', 'A hostname without a path or port is a TCP mapping on port 80.'],
      ],
    },
    {
      kind: 'p',
      text:
        'HTTP routes are what you open in the browser through the gateway. TCP mappings suit databases and anything else that does not speak HTTP.',
    },
    { kind: 'h2', text: 'Publish' },
    {
      kind: 'p',
      text:
        '`publish` forwards a port on the host into the router. Use it to point a desktop database client or a script at an app: `15432 -> db:5432` listens on `127.0.0.1:15432` and forwards to `db` on port 5432.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `psql -h 127.0.0.1 -p 15432    # v1's database, from the host`,
    },
    { kind: 'h2', text: 'Two versions side by side' },
    {
      kind: 'p',
      text:
        'A hostname belongs to one running project, so two versions use different domains. Give the second file `domain: lan2`, and its `bob` route becomes `bob.lan2`. `sax net up` refuses a project whose hostnames a running one already serves.',
    },
    {
      kind: 'steps',
      items: [
        { title: 'Start the first version', code: 'sax net up -d                # router v1, domain lan', lang: 'bash' },
        { title: 'Start the second', text: '`v2.lan` sets `router: v2` and `domain: lan2`.', code: 'sax net up -f v2.lan -d', lang: 'bash' },
        {
          title: 'Open both',
          text: 'Each route is served by its hostname alone.',
          code: `http://bob.lan.localhost:7480     # v1
http://bob.lan2.localhost:7480    # v2`,
          lang: 'text',
        },
      ],
    },
    {
      kind: 'p',
      text:
        'Next: keep several projects in one file with [Projects in ~/.sax.net](/guide/vnet-projects), and learn how browser URLs work in [Gateway, domains and banner](/guide/vnet-gateway). Agents use the same features through the `sax_net_*` [MCP tools](/guide/mcp-server).',
    },
  ],
};
