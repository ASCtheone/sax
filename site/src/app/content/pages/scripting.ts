import { Page } from '../types';

export const scripting: Page = {
  slug: 'scripting',
  title: 'Scripting API',
  summary: 'Drive sessions from CI, shell scripts and agents with -x, --tail, --send and --status.',
  blocks: [
    {
      kind: 'p',
      text:
        'You do not have to attach to a session to use it. Four commands let a script start a process, read its output, type into it and ask for its state. They are the same operations the [MCP server](/guide/mcp-server) gives AI agents.',
    },
    { kind: 'h2', text: 'The commands' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax -x <name> <command...>`', 'Run a command in a new, detached session.'],
        ['`sax --tail <name> [n]`', 'Print the last N lines of the session’s active pane (default 10).'],
        ['`sax --send <name> <text>`', 'Send text to the active pane, as if typed.'],
        ['`sax --status <name>`', 'Print the session’s status as JSON.'],
      ],
    },
    { kind: 'h2', text: 'Start a process: -x' },
    {
      kind: 'p',
      text:
        '`-x` creates the session and returns. The process keeps running in the background after your script moves on, so it suits dev servers, watchers and long jobs.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax -x api node server.js`,
    },
    { kind: 'h2', text: 'Read output: --tail' },
    {
      kind: 'p',
      text:
        '`--tail` prints what is on the active pane: the last 10 lines by default, or as many as you ask for. Use it to check whether a server came up, or to grab the result of a command you sent.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax --tail api        # last 10 lines
sax --tail api 50     # last 50 lines`,
    },
    { kind: 'h2', text: 'Type into a session: --send' },
    {
      kind: 'p',
      text:
        '`--send` types text into the active pane. Nothing runs until Enter, so end a command with `\\n`.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax --send api "npm test\\n"`,
    },
    { kind: 'h2', text: 'Ask for state: --status' },
    {
      kind: 'p',
      text:
        '`--status` prints structured information about a session as JSON, so a script can parse it instead of scraping text. Use `sax -l` for a quick list of every session.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax --status api`,
    },
    { kind: 'h2', text: 'Worked examples' },
    { kind: 'h3', text: 'Start a dev server and check it' },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax -x api node server.js
sax --tail api 20`,
    },
    { kind: 'h3', text: 'Run tests in a session that is already open' },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax --send api "npm test\\n"
sax --tail api 40`,
    },
    { kind: 'h3', text: 'Start a server for CI, then clean up' },
    {
      kind: 'p',
      text:
        'A CI job can start a server in a session, run its checks against it, look at the server’s output if something fails, and kill the session at the end.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax -x web npm run dev
# ... run your checks against the server ...
sax --tail web 100      # the server's output, for the job log
sax --kill web`,
    },
    { kind: 'h3', text: 'Apps in a virtual network' },
    {
      kind: 'p',
      text:
        'Apps started with `sax net up` run as tabs of a session named after the router. Address one app as `<router>.<app>`, and `--tail` and `--send` reach just that tab. Project names work too, from any folder.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax net up -d
sax --tail v1.api 20
sax --send v1.api "npm test\\n"`,
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'For agents',
      text: 'If you are wiring up Claude Code or another agent, use the MCP tools `sax_exec`, `sax_tail`, `sax_send` and `sax_status` instead of shelling out. See [MCP server](/guide/mcp-server).',
    },
  ],
};
