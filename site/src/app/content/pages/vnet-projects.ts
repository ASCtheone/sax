import { Page } from '../types';

export const vnetProjects: Page = {
  slug: 'vnet-projects',
  title: 'Projects in ~/.sax.net',
  summary: 'Keep several virtual network projects in one global file and start them by name from any folder.',
  blocks: [
    {
      kind: 'p',
      text:
        'A `.sax.lan` file describes one project and lives in its folder. When you juggle several projects, or several checkouts of the same one, put them all in `~/.sax.net` instead. Each project gets a name, and every `sax net` command takes that name from any folder.',
    },
    { kind: 'h2', text: 'The file format' },
    {
      kind: 'p',
      text:
        '`~/.sax.net` has a `projects:` map. Each project holds the same keys as a `.sax.lan` file (`sessions`, `routes`, `publish`, `domain` and so on), plus `dir`.',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: '~/.sax.net',
      code: `projects:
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
      api: { cmd: "go run ." }`,
    },
    {
      kind: 'table',
      head: ['Key', 'Meaning'],
      rows: [
        ['`dir`', 'The base folder for relative `cwd` values. Default: the folder the file is in.'],
        ['`router`', 'The router’s name. Default: the project name.'],
        ['everything else', 'Same as in a `.sax.lan` file. See [Virtual networks](/guide/vnet-overview).'],
      ],
    },
    {
      kind: 'p',
      text: 'Any env file may use `projects:`, not only `~/.sax.net`.',
    },
    { kind: 'h2', text: 'List and start projects' },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net projects             # projects of ./.sax.lan and ~/.sax.net, and which are up
sax net up dev2              # start a project by name, from any folder
cd ~/code/dev1/api && sax net up   # no ./.sax.lan: the project whose dir contains this folder
sax net down dev2            # a project or router name`,
    },
    {
      kind: 'p',
      text:
        'Run without a name, `sax net up` uses `./.sax.lan` if there is one. Otherwise it uses the `~/.sax.net` project whose `dir` contains the current folder, so `sax net up` works from any subfolder of a project.',
    },
    { kind: 'h2', text: 'Which file wins' },
    {
      kind: 'p',
      text:
        'A local `./.sax.lan` wins over `~/.sax.net`, also for a project of the same name. That lets you override a global project for one checkout without editing the global file.',
    },
    { kind: 'h2', text: 'Build it from the command line' },
    {
      kind: 'p',
      text:
        'You do not have to edit YAML by hand. `sax net project` adds and changes projects, apps, routes and ports. Edits go to the file the project lives in (from any folder), keep the comments you wrote, and are checked before they are saved.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd ~/code/dev1 && sax net project add dev1 --domain lan     # dir: this folder
sax net project app add dev1 api --cmd "npm run start:dev" --cwd api \\
    --port 3200 --route 'dev1.lan/api/*' --publish 13200    # app + route + host port
sax net project app add dev1 web --port 4200 --route 'dev1.lan/*' -- ng serve
sax net project app add dev1 shop --nx shop -- --port 4300   # one of --cmd, --nx, --npm
sax net project app set dev1 api --npm start:dev             # switch api to an npm script
sax net project route add dev1 'dev1.lan/auth/*' api:3200 --at 1
sax net project show dev1    # apps, routes, ports, URLs
sax net project app rm dev1 web   # also drops web's routes and ports`,
    },
    { kind: 'h3', text: 'Projects' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax net project ls`', 'List projects.'],
        ['`sax net project add <name> [--dir D] [--router R] [--subnet CIDR] [--domain D]`', 'Add a project to `~/.sax.net` (or another file with `-f`). `dir` defaults to the current folder.'],
        ['`sax net project set <name> [same flags]`', 'Change a project’s settings.'],
        ['`sax net project rm <name>`', 'Remove a project.'],
        ['`sax net project show <name>`', 'Show its apps, routes, ports and URLs.'],
      ],
    },
    { kind: 'h3', text: 'Apps' },
    {
      kind: 'p',
      text:
        '`sax net project app add <project> <app>` takes exactly one way to start the app:',
    },
    {
      kind: 'table',
      head: ['Flag', 'Runs'],
      rows: [
        ['`--cmd "..."`', 'A shell command.'],
        ['`-- <command...>`', 'The words after `--` as the command.'],
        ['`--nx <project[:target]>`', 'An nx task: `--nx api` runs `nx run api:serve`. Words after `--` are passed to the task.'],
        ['`--npm <script>`', 'An npm script: `--npm start:dev` runs `npm run start:dev`. Words after `--` are passed to the script.'],
        ['`--cm <service> [--compose FILE]`', 'A compose service on the sax machine (`sax cmm`), showing its logs.'],
      ],
    },
    {
      kind: 'p',
      text:
        'Optional flags: `--cwd D`, `--ip A`, `--env K=V` (repeatable), and `--port N` with any number of `--route PATTERN` and `--publish HOST-PORT`. `app set` takes the same flags plus `--unset-env K`. `app rm` also drops the app’s routes and ports.',
    },
    { kind: 'h3', text: 'Routes and ports' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax net project route add <project> <pattern> <app:port> [--at N]`', 'Add a rule. First match wins; `--at` inserts at a 1-based position.'],
        ['`sax net project route rm <project> <pattern>`', 'Remove a rule.'],
        ['`sax net project port add <project> <host-port> <app:port>`', 'Publish a host port into the project.'],
        ['`sax net project port rm <project> <host-port>`', 'Remove a published port.'],
      ],
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'Applying edits',
      text: 'Edits change the file, not the running apps. Apply them with `sax net up <project>` (new apps, routes) or `sax net restart <project> <app>`.',
    },
    { kind: 'h2', text: 'Names work everywhere' },
    {
      kind: 'p',
      text:
        'Every project command works from any folder. `up`, `down`, `check`, `logs`, `inspect` and `rm` take project names, and so do `sax -a`, `--tail` and `--send`. Address one app as `<project>.<app>`, even when the router has another name:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax -a dev2.api              # dev2's api tab, though dev2's router is named "two"
sax --tail dev2.api 20
sax net logs dev1 api -f
sax net restart dev1 api`,
    },
    {
      kind: 'p',
      text:
        'A project from a folder’s `.sax.lan` is found by name too, once it has been brought up there.',
    },
  ],
};
