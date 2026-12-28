import { Page } from '../types';

export const sessions: Page = {
  slug: 'sessions',
  title: 'Sessions',
  summary: 'Create, attach, detach and kill terminal sessions that keep running after you close the window.',
  blocks: [
    {
      kind: 'p',
      text:
        'A session is a set of shells and processes that sax keeps alive in the background. You attach to it to see it and type into it, and detach when you are done. Closing the terminal window does not stop anything: come back later, reattach, and everything is still running.',
    },
    { kind: 'h2', text: 'Create and attach' },
    {
      kind: 'p',
      text:
        'Run `sax` with no arguments to open the interactive session picker. If no session exists yet, sax creates one named `default` and attaches to it.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax                # session picker (creates "default" if none exist)
sax -ca work       # create session "work" and attach
sax -c build       # create session "build", stay detached
sax -a work        # attach to an existing session`,
    },
    {
      kind: 'p',
      text:
        'Use `-c` when you want a session ready in the background, for example from a script, and `-ca` when you want to start working in it straight away.',
    },
    { kind: 'h2', text: 'Detach' },
    {
      kind: 'p',
      text:
        'Press the prefix **Ctrl+S**, then `d`. The client exits and the session keeps running. Everything inside it, from shells to dev servers, carries on as if you were still watching.',
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'Screen habits',
      text: 'Prefer Screen-style Ctrl+A Ctrl+D? Put `set prefix C-a` and `bind C-d detach` in `~/.saxrc`. See [Configuration](/guide/configuration).',
    },
    { kind: 'h2', text: 'List and kill' },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax -l             # list active sessions (also: sax --list)
sax --kill work    # kill one session and everything in it
sax --kill-all     # kill every session`,
    },
    { kind: 'h2', text: 'Run a command in a session' },
    {
      kind: 'p',
      text:
        '`-x` creates a new session that runs a command, and leaves it detached. This is the usual way to start a dev server or any long-running process you want to check on later. `-xa` does the same and attaches.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax -x api node server.js     # start a server in session "api", detached
sax -xa web npm run dev       # start and attach
sax --tail api 20             # check its last 20 lines without attaching`,
    },
    {
      kind: 'p',
      text:
        'Combined with `--tail`, `--send` and `--status`, this is the base of the [scripting API](/guide/scripting). A session can also run inside a virtual network with `--net`: see [Gateway, domains and banner](/guide/vnet-gateway).',
    },
    { kind: 'h2', text: 'Tabs and panes' },
    {
      kind: 'p',
      text:
        'Each session holds one or more **tabs**, and each tab is split into one or more **panes**. Every pane is its own shell. A few keys cover the basics:',
    },
    {
      kind: 'table',
      head: ['Keys', 'What it does'],
      rows: [
        ['`Ctrl+S c`', 'New tab'],
        ['`Ctrl+S n` / `Ctrl+S p`', 'Next / previous tab'],
        ['`Ctrl+S 1`-`9`', 'Go to tab N'],
        ['`Ctrl+S v` or `Ctrl+S |`', 'Split vertical'],
        ['`Ctrl+S s` or `Ctrl+S -`', 'Split horizontal'],
        ['`Ctrl+S h/j/k/l`', 'Move between panes (vim-style)'],
        ['`Ctrl+S z`', 'Zoom or unzoom the current pane'],
        ['`Ctrl+S "`', 'Window list'],
      ],
    },
    {
      kind: 'p',
      text:
        'The full list is on [Keybindings](/guide/keybindings). Press `Ctrl+S ?` to toggle the command panel inside a session. Mouse support is on unless you set `mouse off` in `~/.saxrc`.',
    },
    { kind: 'h2', text: 'How sessions stay alive' },
    {
      kind: 'p',
      text:
        'sax uses a client-server model. A **server daemon** per session owns the PTYs, the tabs and panes, terminal emulation and rendering. It keeps running when clients disconnect. The **client** you see is thin: it sends keystrokes over IPC and displays the frames the server renders. IPC uses Unix domain sockets on Linux and macOS, and named pipes on Windows.',
    },
    {
      kind: 'p',
      text:
        'Because the daemon does the work, you can attach from a new terminal, drop an SSH connection, or close the window without losing anything. See [Architecture](/guide/architecture) for more.',
    },
    { kind: 'h2', text: 'Copy mode and scrollback' },
    {
      kind: 'p',
      text:
        'Press `Ctrl+S [` to enter copy mode. You can scroll back through a pane’s output, search it, and copy text with vim keys. Paste the copied text into the active pane with `Ctrl+S ]`.',
    },
    {
      kind: 'steps',
      items: [
        { title: 'Enter copy mode', text: 'Press `Ctrl+S [`.' },
        { title: 'Move to the start', text: 'Use `h/j/k/l`, `Ctrl+F`/`Ctrl+B` to page, `g`/`G` for top and bottom, or `/` to search.' },
        { title: 'Mark and yank', text: 'Press `Space` to set a mark, move to the end of the selection, then `y` to yank it.' },
        { title: 'Paste', text: 'Leave with `q` or `Esc`, then press `Ctrl+S ]` to paste.' },
      ],
    },
    {
      kind: 'p',
      text:
        'How many lines each pane keeps is set with `set history-limit` in `~/.saxrc`.',
    },
    { kind: 'h2', text: 'Logging, lock and monitoring' },
    {
      kind: 'table',
      head: ['Keys', 'What it does', 'Command name'],
      rows: [
        ['`Ctrl+S H`', 'Toggle logging of the current pane', '`toggle-log`'],
        ['`Ctrl+S Ctrl+x`', 'Lock the session', '`lock`'],
        ['`Ctrl+S M`', 'Monitor the pane for activity', '`monitor-activity`'],
        ['`Ctrl+S _`', 'Monitor the pane for silence', '`monitor-silence`'],
      ],
    },
    {
      kind: 'p',
      text:
        'Activity monitoring is for a pane you expect to wake up, such as one waiting on a build. Silence monitoring is the reverse: a busy pane you expect to go quiet. The command names in the last column are what you use to rebind these keys in `~/.saxrc`.',
    },
  ],
};
