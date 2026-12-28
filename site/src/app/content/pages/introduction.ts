import { Page } from '../types';

export const introduction: Page = {
  slug: 'introduction',
  title: 'Introduction',
  summary: 'What sax is, what each part does, and how this guide is organised.',
  blocks: [
    {
      kind: 'p',
      text:
        'sax is one tool for the work around your code: terminal sessions that outlive the window, dev servers side by side on virtual networks, a container engine with a Docker API, compose projects you can run in production, and sandboxes and micro-VMs for code you do not trust. AI agents drive all of it through a built-in MCP server.',
    },
    { kind: 'h2', text: 'The parts' },
    {
      kind: 'table',
      head: ['Part', 'What it gives you', 'Commands'],
      rows: [
        ['Terminal', 'Persistent sessions with tabs, panes, scrollback and a scripting API.', '`sax`, `sax -a`, `sax --tail`'],
        ['Virtual networks', 'Several versions of an app on the same ports, with compose-style names. No Docker, VM or sudo.', '`sax net`'],
        ['Container engine', 'A Docker API on containerd: natively on Linux, in a fast Linux VM on macOS.', '`sax cm`, `docker`'],
        ['Compose', '`compose.yaml` projects with zero-downtime rollouts, backups and systemd units.', '`sax cmm`'],
        ['Sandboxes', 'Containers for agents whose only way out is an egress allow-list.', '`sax cm sandbox`'],
        ['Micro-VMs', 'A container in its own lightweight VM, with its own kernel.', '`docker run --isolation vm`'],
        ['MCP server', 'All of the above as tools for Claude Code and other agents.', '`sax mcp`'],
      ],
    },
    { kind: 'h2', text: 'A core and modules' },
    {
      kind: 'p',
      text:
        'Every install gives you the small sax **core**. You add the modules you use: **term** (sessions, `sax net`, `sax cmm`, `sax mcp`), **cm** (the container engine, machines, builds and sandboxes) and **vm** (the saxvm micro-VM runtime). `sxp -i term` installs one; a command whose module is missing offers to install it. See [Modules](/guide/modules).',
    },
    { kind: 'h2', text: 'Platforms' },
    {
      kind: 'list',
      items: [
        '**Linux** (amd64, arm64): everything, with the container engine running natively as systemd services.',
        '**macOS** (Apple silicon, Intel): everything; containers run in a sax machine, a Linux VM that boots in under a second on Apple silicon.',
        '**Windows** (amd64): terminal sessions, the scripting API and MCP. Virtual networks are not available on Windows.',
      ],
    },
    { kind: 'h2', text: 'How to read this guide' },
    {
      kind: 'list',
      items: [
        'New here? [Install sax](/guide/installation), then follow the [quick start](/guide/quick-start).',
        'Running dev servers? Read [Sessions](/guide/sessions), then [Virtual networks](/guide/vnet-overview).',
        'Replacing Docker? Start at [The container engine](/guide/container-engine) and [Compose](/guide/compose).',
        'Running a real stack on a server? Go to [Run in production](/guide/run-in-production).',
        'Wiring up an agent? See [MCP server](/guide/mcp-server) and [Sandboxes](/guide/sandboxes).',
      ],
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'Short names',
      text: 'Most commands have short forms: `sxp` is `sax plugin`, `sxcm` is `sax cm`, `sxvm` is `sax vm`, and `sxcm m st` is `sax cm machine status`. This guide spells commands out in full.',
    },
  ],
};
