import { Page } from '../types';

export const configuration: Page = {
  slug: 'configuration',
  title: 'Configuration',
  summary: 'Set your shell, prefix, theme, environment, keybindings and startup layout in ~/.saxrc.',
  blocks: [
    {
      kind: 'p',
      text:
        'sax reads a zsh-flavored config file when it starts. It is a simple line-based language: one directive per line. You use it to pick your shell and theme, inject environment variables, change keybindings and build a layout for new sessions.',
    },
    { kind: 'h2', text: 'Where sax looks' },
    {
      kind: 'p',
      text: 'sax uses the first file it finds:',
    },
    {
      kind: 'list',
      ordered: true,
      items: [
        '`$SAXRC`, if the variable is set.',
        '`~/.saxrc`.',
        '`<config-dir>/saxrc`: `%APPDATA%\\sax\\saxrc` on Windows, `~/.sax/saxrc` elsewhere.',
      ],
    },
    {
      kind: 'p',
      text:
        'A missing file is fine: the defaults apply. A malformed line is skipped with a warning in the session log. It never crashes sax.',
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'When changes apply',
      text: 'Changes take effect on newly created sessions. Sessions that are already running keep the settings they started with.',
    },
    { kind: 'h2', text: 'File syntax' },
    {
      kind: 'list',
      items: [
        'Lines that begin with `#` are comments.',
        'End a line with `\\` to continue it onto the next line.',
        'Arguments are quoted the shell way, as in `run "split-v"` or `unbind \'"\'`.',
      ],
    },
    { kind: 'h2', text: 'Directives' },
    {
      kind: 'table',
      head: ['Directive', 'Purpose'],
      rows: [
        ['`set <key> <value>`', 'Set an option: `shell`, `prefix`, `theme`, `theme.<field>`, `history-limit`, `default-dir`, `mouse`.'],
        ['`setenv KEY value`', 'An environment variable for every pane sax spawns.'],
        ['`export KEY=value`', 'The same, written the shell way.'],
        ['`bind <key> <command>`', 'Bind a key in prefix mode to a sax command.'],
        ['`unbind <key>`', 'Remove a binding, including a default one.'],
        ['`hook new-pane "<cmd>"`', 'A shell command typed into every new pane, like a snippet of `.zshrc`.'],
        ['`run "<cmd>"`', 'A layout command run when a session is created: `split-v`, `split-h`, `new-tab`, `select-tab N`.'],
        ['`source <path>`', 'Include another `.saxrc` file.'],
      ],
    },
    { kind: 'h2', text: 'Options' },
    {
      kind: 'table',
      head: ['Option', 'What it sets', 'Example'],
      rows: [
        ['`shell`', 'Default shell for new panes: a name on `PATH` or an absolute path.', '`set shell zsh`'],
        ['`prefix`', 'The prefix key. The default is `C-s` (Ctrl+S).', '`set prefix C-a`'],
        ['`theme`', 'The color theme preset.', '`set theme tokyo-night`'],
        ['`theme.<field>`', 'Override one color of the chosen theme.', '`set theme.accent #ff9e64`'],
        ['`history-limit`', 'Scrollback lines kept per pane.', '`set history-limit 10000`'],
        ['`default-dir`', 'Working directory for new sessions when none is given with `--dir`.', '`set default-dir ~/code`'],
        ['`mouse`', 'Mouse support. It is on unless you turn it off.', '`set mouse off`'],
      ],
    },
    { kind: 'h2', text: 'Keybindings' },
    {
      kind: 'p',
      text:
        '`bind` and `unbind` change what a key does after the prefix. sax starts from the [default keys](/guide/keybindings), applies `set prefix`, then every `unbind`, then every `bind`.',
    },
    { kind: 'h3', text: 'Key specs' },
    {
      kind: 'p',
      text:
        'Write modifiers as prefixes: `C-` for Ctrl, `M-` for Alt and `S-` for Shift. For example `C-a`, `M-x`. A plain character such as `|` or `-` is the key itself.',
    },
    { kind: 'h3', text: 'Bindable commands' },
    {
      kind: 'table',
      head: ['Group', 'Commands'],
      rows: [
        ['Tabs', '`new-tab` `next-tab` `prev-tab` `select-tab N` `close-tab` `window-list`'],
        ['Panes', '`split-v` `split-h` `pane-left` `pane-right` `pane-up` `pane-down` `close-pane` `zoom`'],
        ['Session', '`detach` `copy-mode` `paste` `toggle-log` `lock` `monitor-activity` `monitor-silence` `help`'],
      ],
    },
    {
      kind: 'code',
      lang: 'sh',
      title: '~/.saxrc',
      code: `bind | split-v
bind - split-h
bind C-d detach
unbind '"'          # remove the window list from "`,
    },
    { kind: 'h2', text: 'Themes' },
    {
      kind: 'p',
      text:
        'Four presets ship with sax: `neon-blue` (the default), `gruvbox`, `catppuccin-mocha` and `tokyo-night`. Pick one with `set theme`, then override single colors with `set theme.<field>`.',
    },
    {
      kind: 'table',
      head: ['Field', 'Field', 'Field'],
      rows: [
        ['`bg`', '`fg`', '`fg_muted`'],
        ['`accent`', '`accent_secondary`', '`surface`'],
        ['`surface_dark`', '`success`', '`border_inactive`'],
      ],
    },
    {
      kind: 'p',
      text:
        'Field names with an underscore also accept a dash, so `theme.fg-muted` works too. You can also list and apply presets from the command line:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax themes                 # list presets, mark the current one
sax themes set gruvbox     # apply a preset (restart sessions to see it)`,
    },
    { kind: 'h2', text: 'Startup: run and hook' },
    {
      kind: 'p',
      text:
        '`run` builds a layout when a session is created. It takes sax layout commands, not shell commands. `hook new-pane` is the opposite: a shell command typed into every new pane as it starts.',
    },
    {
      kind: 'code',
      lang: 'sh',
      code: `run "split-v"                     # every new session starts split in two
hook new-pane "echo welcome to sax"`,
    },
    { kind: 'h2', text: 'A full example' },
    {
      kind: 'p',
      text: 'This is the commented example from the repository (`examples/saxrc`). Copy it to `~/.saxrc` and edit it.',
    },
    {
      kind: 'code',
      lang: 'sh',
      title: '~/.saxrc',
      code: `# Example ~/.saxrc — sax configuration (zsh-flavored)
#
# Copy this to ~/.saxrc (or set $SAXRC to point elsewhere). Lines beginning
# with '#' are comments. End a line with '\\' to continue it onto the next.
# A malformed line is skipped with a warning, never a crash.

# Options  ( set <key> <value> )

# Default shell for new panes (a name on PATH or an absolute path).
set shell zsh

# Prefix key (default is C-s / Ctrl+S). Modifiers: C=ctrl, M=alt, S=shift.
set prefix C-a

# Color theme: one of neon-blue, gruvbox, catppuccin-mocha, tokyo-night.
set theme tokyo-night

# Override individual theme colors on top of the chosen preset.
set theme.accent #ff9e64

# Scrollback lines retained per pane.
set history-limit 10000

# Default working directory for new sessions when none is given with --dir.
set default-dir ~/code

# Environment  ( setenv KEY value  |  export KEY=value )
# Injected into every pane sax spawns.

setenv EDITOR nvim
export PAGER=less

# Keybindings  ( bind <key> <command> | unbind <key> )
# Commands: new-tab next-tab prev-tab select-tab N close-tab split-v split-h
#           pane-left pane-right pane-up pane-down close-pane zoom detach
#           copy-mode paste window-list toggle-log lock
#           monitor-activity monitor-silence help

bind | split-v
bind - split-h
# unbind '"'   # remove a default binding (here: the window list)

# Startup

# run: sax layout commands executed when a session is created.
#      Supported: split-v, split-h, new-tab, select-tab N.
run "split-v"

# hook new-pane: shell commands typed into every newly spawned pane,
#                like a snippet of ~/.zshrc that runs on each shell.
hook new-pane "echo welcome to sax"

# Modularity

# source ~/.config/sax/extra.saxrc`,
    },
  ],
};
