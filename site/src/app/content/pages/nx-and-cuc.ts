import { Page } from '../types';

export const nxAndCuc: Page = {
  slug: 'nx-and-cuc',
  title: 'NX workspaces and cuc',
  summary: 'Serve NX monorepo apps as sessions, and run Claude Code inside the cuc dev container.',
  blocks: [
    {
      kind: 'p',
      text:
        'sax has two shortcuts for common setups. `sax nx` finds the dev servers in an NX monorepo and runs each one as its own session. `sax cuc` brings up the cuc dev container and runs Claude Code inside it as a sax session, so you can detach from it and drive it like any other session.',
    },
    { kind: 'h2', text: 'NX workspaces' },
    {
      kind: 'p',
      text:
        'sax scans for `nx.json` and `project.json` files and finds targets named `serve`, `dev` or `start`. Each app runs as a detached session named after the project.',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax nx`', 'List the projects that have a serve target.'],
        ['`sax nx serve`', 'Pick an app from an interactive list and serve it.'],
        ['`sax nx serve <app>`', 'Serve one app.'],
        ['`sax nx <app>`', 'Shorthand for `sax nx serve <app>`.'],
        ['`sax nx stop <app>`', 'Stop one app.'],
        ['`sax nx stop`', 'Stop every NX session.'],
      ],
    },
    { kind: 'h3', text: 'Example' },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd ~/code/monorepo
sax nx                    # see what can be served
sax nx frontend           # start "frontend" in session "frontend"
sax --tail frontend 20    # check it came up
sax -a frontend           # watch it live; Ctrl+S d to detach
sax nx stop               # stop all NX sessions`,
    },
    {
      kind: 'p',
      text:
        'Because each app is a normal session, the [scripting API](/guide/scripting) works on it, and agents can use the `sax_nx_list`, `sax_nx_serve` and `sax_nx_stop` [MCP tools](/guide/mcp-server).',
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'Several NX apps on one network',
      text: 'To run NX apps side by side with routes between them, list them in a `.sax.lan` file with `{ nx: shop }` and start them with `sax net up`. See [Virtual networks](/guide/vnet-overview).',
    },
    { kind: 'h2', text: 'The cuc dev container' },
    {
      kind: 'p',
      text:
        '[cuc](https://github.com/ASCtheone/cuc) is a dev container for Claude Code. `sax cuc` brings it up and runs a **Claude Code instance inside it as a sax session** named `cuc-claude`. The containerized Claude then gets detach and reattach, plus the scripting and MCP API.',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cuc up`', 'Build and start the container with `docker compose` when a compose file is found nearby; otherwise pull and run `ghcr.io/asctheone/cuc`.'],
        ['`sax cuc claude`', 'Launch Claude inside the container, or attach to it (session `cuc-claude`).'],
        ['`sax cuc status`', 'Container and session state as JSON.'],
        ['`sax cuc down`', 'Stop the session and the container.'],
      ],
    },
    {
      kind: 'steps',
      items: [
        { title: 'Start the container', text: 'The first build can take minutes.', code: 'sax cuc up', lang: 'bash' },
        { title: 'Start Claude inside it', text: '`claude` needs the container to be running.', code: 'sax cuc claude', lang: 'bash' },
        {
          title: 'Detach and check in later',
          text: 'Press `Ctrl+S d` to detach. Read its output without attaching, or reattach.',
          code: `sax --tail cuc-claude 30
sax -a cuc-claude`,
          lang: 'bash',
        },
        { title: 'Shut it down', code: 'sax cuc down', lang: 'bash' },
      ],
    },
    {
      kind: 'p',
      text:
        'Agents get the same through `sax_cuc_up`, `sax_cuc_claude`, `sax_cuc_status` and `sax_cuc_down`. After `sax_cuc_claude`, an agent drives the inner Claude with `sax_tail` and `sax_send` on `cuc-claude`.',
    },
  ],
};
