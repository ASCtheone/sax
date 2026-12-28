import { Page } from '../types';

export const keybindings: Page = {
  slug: 'keybindings',
  title: 'Keybindings',
  summary: 'Every default key in a sax session, grouped by tabs, panes, session and copy mode.',
  blocks: [
    {
      kind: 'p',
      text:
        'Inside a session, every sax command starts with the prefix key. Press the prefix, let go, then press the command key. The default prefix is **Ctrl+S**, so `Ctrl+S d` means: press Ctrl+S, then `d`.',
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'Change any key',
      text: 'The prefix and every binding below can be changed in `~/.saxrc` with `set prefix`, `bind` and `unbind`. The right-hand column gives the command name to use there. See [Configuration](/guide/configuration).',
    },
    { kind: 'h2', text: 'Tabs' },
    {
      kind: 'table',
      head: ['Key', 'Action', 'Command'],
      rows: [
        ['`c`', 'New tab', '`new-tab`'],
        ['`n`', 'Next tab', '`next-tab`'],
        ['`p`', 'Previous tab', '`prev-tab`'],
        ['`1`-`9`', 'Go to tab N', '`select-tab N`'],
        ['`X`', 'Close tab', '`close-tab`'],
        ['`"`', 'Window list', '`window-list`'],
      ],
    },
    { kind: 'h2', text: 'Panes' },
    {
      kind: 'table',
      head: ['Key', 'Action', 'Command'],
      rows: [
        ['`v` or `|`', 'Split vertical', '`split-v`'],
        ['`s` or `-`', 'Split horizontal', '`split-h`'],
        ['`h`', 'Move to the pane on the left', '`pane-left`'],
        ['`j`', 'Move to the pane below', '`pane-down`'],
        ['`k`', 'Move to the pane above', '`pane-up`'],
        ['`l`', 'Move to the pane on the right', '`pane-right`'],
        ['`x`', 'Close pane', '`close-pane`'],
        ['`z`', 'Zoom or unzoom pane', '`zoom`'],
      ],
    },
    { kind: 'h2', text: 'Session' },
    {
      kind: 'table',
      head: ['Key', 'Action', 'Command'],
      rows: [
        ['`d`', 'Detach (the session keeps running)', '`detach`'],
        ['`[`', 'Enter copy and scrollback mode', '`copy-mode`'],
        ['`]`', 'Paste from the copy buffer', '`paste`'],
        ['`H`', 'Toggle pane logging', '`toggle-log`'],
        ['`Ctrl+x`', 'Lock session', '`lock`'],
        ['`M`', 'Monitor activity', '`monitor-activity`'],
        ['`_`', 'Monitor silence', '`monitor-silence`'],
        ['`?`', 'Toggle the command panel', '`help`'],
      ],
    },
    { kind: 'h2', text: 'Copy mode' },
    {
      kind: 'p',
      text:
        'Enter copy mode with `Ctrl+S [`. These keys work without the prefix while you are in it:',
    },
    {
      kind: 'table',
      head: ['Key', 'Action'],
      rows: [
        ['`h/j/k/l`', 'Move the cursor'],
        ['`Ctrl+F` / `Ctrl+B`', 'Page down / up'],
        ['`g` / `G`', 'Top / bottom'],
        ['`Space`', 'Set mark'],
        ['`y`', 'Yank the selection'],
        ['`/`', 'Search'],
        ['`q` / `Esc`', 'Exit copy mode'],
      ],
    },
    { kind: 'h2', text: 'Examples of rebinding' },
    {
      kind: 'p',
      text:
        'A Screen-style setup uses Ctrl+A as the prefix and Ctrl+A Ctrl+D to detach:',
    },
    {
      kind: 'code',
      lang: 'sh',
      title: '~/.saxrc',
      code: `set prefix C-a
bind C-d detach`,
    },
    {
      kind: 'p',
      text:
        'To free a key, unbind it. This removes the window list from `"`:',
    },
    {
      kind: 'code',
      lang: 'sh',
      title: '~/.saxrc',
      code: `unbind '"'`,
    },
    {
      kind: 'p',
      text: 'Changes take effect on sessions created after you save the file.',
    },
  ],
};
