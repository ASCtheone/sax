import { Page } from '../types';

export const modules: Page = {
  slug: 'modules',
  title: 'Modules',
  summary: 'The sax core, the term, cm and vm modules, and how to install, update and find them.',
  blocks: [
    {
      kind: 'p',
      text:
        'sax is split into a small core and three modules, so a laptop that only needs terminal sessions does not carry a container engine, and a server that only runs containers does not need the rest. You install the core once and add modules with `sxp`.',
    },

    { kind: 'h2', text: 'What each part contains' },
    {
      kind: 'table',
      head: ['Part', 'What it gives you', 'Commands'],
      rows: [
        ['**core**', 'Updates, module management and help. Every install has it.', '`sax update`, `sax plugin` (`sxp`), `sax help`'],
        ['**term**', 'Terminal sessions, the scripting API, the MCP server, NX and cuc, virtual networks, compose.', '`sax`, `sax -a`, `sax mcp`, `sax nx`, `sax cuc`, `sax net`, `sax cmm`, `sax themes`'],
        ['**cm**', 'The container engine side: machines, image builds, docker contexts, sandboxes, agent images, monitoring and volume backups. On Apple silicon it brings the container machine.', '`sax cm` (`sxcm`)'],
        ['**vm**', 'The saxvm runtime, which runs a container in its own micro-VM.', '`sax vm` (`sxvm`)'],
      ],
    },
    {
      kind: 'p',
      text:
        'The release binaries, the Mac pkg and Homebrew install only the core. The Linux engine tarball installs the core with every module, and `go install` builds sax with every module built in.',
    },

    { kind: 'h2', text: 'Install and update modules' },
    {
      kind: 'p',
      text: '`sxp` is the short name of `sax plugin`. Run it bare to see where you stand, with a name to install, and with `-i` alone to update everything.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sxp              # each module: installed version, latest release, status
sxp -i term      # install a module, or update it
sxp -i term cm   # several at once
sxp -i           # update sax and every installed module`,
    },
    {
      kind: 'p',
      text:
        'The status column says what to do: `not installed: sxp -i cm`, `doesn\'t match sax 1.19.1: sxp -i cm`, `update available` or `up to date`. `sax plugin install cm`, `sxp i cm` and `sxp -i cm` all do the same thing.',
    },

    { kind: 'h2', text: 'Versions move in lockstep' },
    {
      kind: 'p',
      text:
        'Every module has the same version as the core. When a newer release is out, `sxp -i` first updates sax itself (or, for a package-manager install, tells you which `brew`, `apt` or `dnf` command does), then installs the modules at that version.',
    },
    {
      kind: 'p',
      text:
        'Every download is checked against the release\'s `modules.json`, which is signed with an ed25519 key built into sax. A module whose archive does not match, or a `modules.json` whose signature does not verify, is refused.',
    },

    { kind: 'h2', text: 'A missing module' },
    {
      kind: 'p',
      text: 'Run a command whose module is not installed and sax offers to install it on the spot:',
    },
    {
      kind: 'code',
      lang: 'text',
      code: "The cm module isn't installed (…). Install it now? [Y/n]",
    },
    {
      kind: 'p',
      text: 'Enter or `y` installs it and the command goes on. Without a terminal (in a script or CI job) sax asks nothing and does not install anything.',
    },

    { kind: 'h2', text: 'Help without modules' },
    {
      kind: 'p',
      text:
        '`sax help` works with only the core. It lists every command grouped by the module it comes from, and marks a group that is not installed, for example `cm (not installed: sxp -i cm)`. With term installed, `sax help` is term\'s full help. `sax <command> help` shows a command\'s own help.',
    },
    {
      kind: 'p',
      text: 'A word that is not a command shows the same help, with the closest command first:',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `$ sax pluggin
sax: unknown command "pluggin": did you mean "plugin"?`,
    },

    { kind: 'h2', text: 'Where modules live' },
    {
      kind: 'list',
      items: [
        '**Per user:** `sxp -i` installs modules into `~/.sax/modules`. This is how modules are installed with the pkg, Homebrew, the release binaries and the one-liners.',
        '**Linux packages:** the module packages put them in `/usr/libexec/sax`, and the package manager updates them (`sax update` says so). `sxp -i` can still install a module per user, into `~/.sax/modules`.',
      ],
    },

    { kind: 'h3', text: 'Linux packages' },
    {
      kind: 'p',
      text: 'On Linux the deb and rpm packages are split the same way as the modules, all at the same version:',
    },
    {
      kind: 'table',
      head: ['Package', 'Contains'],
      rows: [
        ['`sax`', 'the core: `sax`, `sxp`, `sxcm`, `sxvm`'],
        ['`sax-term`', 'terminal sessions, dev servers, `sax mcp`, `sax cmm`'],
        ['`sax-cm`', 'the container engine and its systemd services'],
        ['`sax-vm`', 'saxvm: the shim, guest kernel, Cloud Hypervisor and virtiofsd (not in the release assets yet)'],
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sudo apt install ./sax_*.deb ./sax-term_*.deb ./sax-cm_*.deb
sudo dnf install ./sax-[0-9]*.rpm ./sax-term-*.rpm ./sax-cm-*.rpm`,
    },
    {
      kind: 'p',
      text: 'The full download commands are in [Installation](/guide/installation).',
    },

    { kind: 'h2', text: 'Short names and short forms' },
    {
      kind: 'p',
      text:
        'Each module command has a short name, and its subcommands have short forms. Both spellings always work, and help and error messages use the one you typed: `sxcm help` shows `usage: sxcm build ...`, while `sax cm help` shows `usage: sax cm build ...`.',
    },
    {
      kind: 'table',
      head: ['Command', 'Short name', 'Short forms'],
      rows: [
        ['`sax plugin`', '`sxp`', '`ls` (list), `i` (install, also `-i`)'],
        ['`sax cm`', '`sxcm`', '`b` (build), `ctx` (context), `sb` (sandbox), `m` (machine), `img` (image), `vol` (volume)'],
        ['`sax cm machine`', '`sxcm m`', '`up` (start), `down` (stop), `st` (status), `sh` (ssh)'],
        ['`sax vm`', '`sxvm`', '`st` (status), `v` (version)'],
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm machine status     # the long way
sxcm m st                 # the same
sax plugin install cm     # = sxp i cm = sxp -i cm
sxvm v                    # = sax vm version`,
    },
  ],
};
