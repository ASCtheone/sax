import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { Meta, Title } from '@angular/platform-browser';
import { RouterLink } from '@angular/router';
import { InstallTabs } from './install-tabs';

interface Feature {
  readonly title: string;
  readonly text: string;
  readonly command: string;
  readonly link: string;
}

interface Stage {
  readonly name: string;
  readonly text: string;
  readonly points: readonly string[];
}

/** The landing page: what sax is, what it does, and how to install it. */
@Component({
  selector: 'sax-home',
  imports: [RouterLink, InstallTabs],
  changeDetection: ChangeDetectionStrategy.OnPush,
  templateUrl: './home.html',
  styleUrl: './home.scss',
})
export class Home {
  protected readonly features: readonly Feature[] = [
    {
      title: 'Sessions that outlive the window',
      text: 'Tabs, panes, scrollback and copy mode. Detach, close the terminal, reattach later: your shells and servers keep running.',
      command: 'sax -ca work',
      link: '/guide/sessions',
    },
    {
      title: 'Virtual networks',
      text: 'Run two versions of the same app on the same ports, each with its own api, db and bob.lan. No Docker, no VM, no sudo.',
      command: 'sax net up',
      link: '/guide/vnet-overview',
    },
    {
      title: 'A container engine',
      text: 'A Docker API on containerd. Native systemd services on Linux, a Linux VM that boots in under a second on Apple silicon.',
      command: 'sax cm machine start',
      link: '/guide/container-engine',
    },
    {
      title: 'Compose, ready for servers',
      text: 'Your compose.yaml, with zero-downtime rollouts, volume backups and a systemd unit that brings it up at boot.',
      command: 'sax cmm up --rollout',
      link: '/guide/compose',
    },
    {
      title: 'Sandboxes for agents',
      text: 'Containers whose only way out is an egress proxy with an allow-list. Credentials are injected on the way out, never handed in.',
      command: 'sax cm sandbox run',
      link: '/guide/sandboxes',
    },
    {
      title: 'Micro-VMs',
      text: 'Run a container in its own lightweight VM with its own kernel, for code you do not trust.',
      command: 'docker run --isolation vm',
      link: '/guide/saxvm',
    },
    {
      title: 'Monitoring and alerts',
      text: 'Webhook alerts when a container dies, turns unhealthy or loops, when the engine stops answering, or when the disk fills.',
      command: 'sax cm monitor',
      link: '/guide/monitoring',
    },
    {
      title: 'Built for AI agents',
      text: 'A built-in MCP server gives Claude Code and other agents sessions, logs, dev servers, networks and images as tools.',
      command: 'sax mcp',
      link: '/guide/mcp-server',
    },
  ];

  protected readonly stages: readonly Stage[] = [
    {
      name: 'Develop',
      text: 'Everything you run while you code, in one place.',
      points: ['Dev servers in detached sessions', 'NX serve targets by name', 'Side-by-side versions on virtual networks'],
    },
    {
      name: 'Build',
      text: 'Images and environments without Docker Desktop.',
      points: ['BuildKit builds on the engine', 'Agent images from a recipe', 'Multi-platform pushes with SBOM'],
    },
    {
      name: 'Run',
      text: 'One Linux host, run properly.',
      points: ['Starts at boot, survives engine restarts', 'Rolling updates with port takeover', 'Scheduled backups and alerts'],
    },
  ];

  constructor() {
    inject(Title).setTitle('sax: sessions, networks and containers in one tool');
    inject(Meta).updateTag({
      name: 'description',
      content:
        'sax is a terminal multiplexer, a virtual network for dev servers, and a container engine with a Docker API, compose rollouts, sandboxes and an MCP server.',
    });
  }
}
