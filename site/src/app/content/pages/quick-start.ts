import { Page } from '../types';

export const quickStart: Page = {
  slug: 'quick-start',
  title: 'Quick start',
  summary: 'A ten-minute tour: sessions, splits, dev servers, a virtual network, containers and the MCP server.',
  blocks: [
    {
      kind: 'p',
      text:
        'This tour walks through the main parts of sax in the order you will likely meet them. It assumes you have [installed sax](/guide/installation) and the **term** module (`sxp -i term`). The container part also needs the **cm** module (`sxp -i cm`).',
    },

    { kind: 'h2', text: 'Your first session' },
    {
      kind: 'p',
      text:
        'A session is a set of shells that keeps running in the background. Create one and attach to it, do some work, then detach. The shells keep running after you close the terminal.',
    },
    {
      kind: 'steps',
      items: [
        {
          title: 'Create a session and attach',
          lang: 'bash',
          code: 'sax -ca work',
        },
        {
          title: 'Detach',
          text: 'Press `Ctrl+S`, then `d`. You are back in your normal shell; the session keeps running.',
        },
        {
          title: 'See what is running',
          lang: 'bash',
          code: 'sax -l',
        },
        {
          title: 'Reattach',
          text: 'Plain `sax` opens an interactive picker instead, and creates a session called `default` if none exist.',
          lang: 'bash',
          code: 'sax -a work',
        },
      ],
    },

    { kind: 'h2', text: 'Split the window' },
    {
      kind: 'p',
      text:
        'Every key command starts with the prefix `Ctrl+S`. Inside a session, press `Ctrl+S v` to split vertically and `Ctrl+S s` to split horizontally. Move between panes with `Ctrl+S h`, `j`, `k` and `l`, zoom one with `Ctrl+S z`, and open a new tab with `Ctrl+S c`. `Ctrl+S ?` shows the command panel. The full list is in [Keybindings](/guide/keybindings).',
    },

    { kind: 'h2', text: 'Run a dev server in the background' },
    {
      kind: 'p',
      text:
        '`sax -x` starts a command in a new detached session. You never need to attach to it: read its output with `--tail` and type into it with `--send`. Scripts, CI jobs and agents use the same commands.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax -x api node server.js      # start it, detached
sax --tail api 20              # the last 20 lines of its output
sax --send api "npm test\\n"    # type into it (\\n is Enter)
sax --status api               # its state as JSON
sax --kill api                 # stop it`,
    },
    {
      kind: 'p',
      text: 'More in [Sessions](/guide/sessions) and [Scripting](/guide/scripting).',
    },

    { kind: 'h2', text: 'Two apps on a virtual network' },
    {
      kind: 'p',
      text:
        'A `.sax.lan` file describes the apps of a project and how they reach each other. `sax net up` starts each app in its own tab of one session, on its own virtual IP. Apps find each other by name, and you open them in the browser by hostname. No Docker, VM or sudo is involved. This works on Linux and macOS.',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: '.sax.lan',
      code: `router: v1
sessions:
  api: { cwd: ./api, cmd: "npm run start:dev" }
  web: { cwd: ./web, cmd: "ng serve" }
routes:
  - bob/api/* -> api:3200
  - bob/*     -> web:4200`,
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net check        # validate the file
sax net up           # start both apps as tabs of session v1 and attach
                     # Ctrl+S n/p switches tabs, Ctrl+S d detaches
sax net logs v1 -f   # every app's output, "api | ..." and "web | ..."
sax net down v1      # stop them`,
    },
    {
      kind: 'p',
      text:
        'Open `http://bob.lan.localhost:7480` in your browser: `/api/...` goes to the api app, everything else to web. After a one-time `sax net register` (one sudo prompt), `http://bob.lan` works too. Inside the network, web reaches the api at `http://api:3200`. See [Virtual networks](/guide/vnet-overview) and [Projects](/guide/vnet-projects).',
    },

    { kind: 'h2', text: 'Containers' },
    { kind: 'h3', text: 'Start the engine' },
    {
      kind: 'p',
      text:
        'On macOS, containers run in a sax machine, a Linux VM. Start it once; it boots in under a second on Apple silicon. On Linux, the engine runs natively as a systemd service, so you only check that it is up.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm machine start      # macOS: boot the default machine
sax cm machine status     # macOS: the machine; Linux: the engine and BuildKit`,
    },
    { kind: 'h3', text: 'Run a container' },
    {
      kind: 'p',
      text:
        'sax replaces the docker CLI: `sax cm run`, `ps`, `logs`, `exec`, `stop` and `rm` take docker\'s flags. See [Run and manage containers](/guide/container-engine#run-and-manage-containers).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm run --rm alpine echo hello
sax cm run -d --name web -p 8080:80 nginx:alpine
sax cm ps
sax cm logs web
sax cm stop web && sax cm rm web`,
    },
    { kind: 'h3', text: 'A compose project' },
    {
      kind: 'p',
      text: '`sax cmm` reads `compose.yaml` the way `docker compose` does and runs it on the engine. Here is a web server and a database:',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: 'compose.yaml',
      code: `services:
  db:
    image: postgres:17-alpine
    environment: { POSTGRES_PASSWORD: example }
    volumes: [pg:/var/lib/postgresql/data]
    healthcheck: {test: ["CMD", "pg_isready", "-U", "postgres"], interval: 5s, retries: 10}
  web:
    image: nginx:alpine
    ports: ["127.0.0.1:8080:80"]
    depends_on: {db: {condition: service_healthy}}
volumes:
  pg: {}`,
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm up -d --wait     # start it and wait until it is healthy
sax cmm ps               # services, state and health
sax cmm logs -f web      # follow web's logs
sax cmm view             # or: a sax session with one tab per service
sax cmm down             # stop and remove the containers`,
    },
    {
      kind: 'p',
      text:
        'Read on in [The container engine](/guide/container-engine), [Compose](/guide/compose) and, for zero-downtime updates, [Rollouts](/guide/compose-rollout).',
    },

    { kind: 'h2', text: 'Connect Claude Code' },
    {
      kind: 'p',
      text:
        'sax has a built-in MCP server, so an agent can start, read and drive sessions itself. Add it to your Claude Code config in `~/.claude.json`:',
    },
    {
      kind: 'code',
      lang: 'json',
      code: `{
  "mcpServers": {
    "sax": {
      "command": "sax",
      "args": ["mcp"],
      "type": "stdio"
    }
  }
}`,
    },
    {
      kind: 'p',
      text: 'The agent then has tools such as `sax_exec`, `sax_tail` and `sax_send`. See [MCP server](/guide/mcp-server) for the full list.',
    },

    { kind: 'h2', text: 'Where to go next' },
    {
      kind: 'list',
      items: [
        'Make sax yours: [Configuration](/guide/configuration).',
        'Run a stack on a real server: [Run in production](/guide/run-in-production).',
        'Give agents a safe place to work: [Sandboxes](/guide/sandboxes) and [Agent images](/guide/agent-images).',
        'Look up a command: [CLI reference](/guide/cli-reference).',
      ],
    },
  ],
};
