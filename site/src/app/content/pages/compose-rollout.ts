import { Page } from '../types';

export const composeRollout: Page = {
  slug: 'compose-rollout',
  title: 'Zero-downtime updates',
  summary: 'sax cmm up --rollout: start the new container beside the old one, hand over the port once healthy, keep the old one if it fails.',
  blocks: [
    {
      kind: 'p',
      text:
        'A plain `up` replaces a changed service by stopping the old container and starting a new one. In between, nothing answers on its port. `sax cmm up --rollout` updates changed services without that gap: the new container starts next to the old one, and takes over the published ports only when it is ready.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `# change the image tag in compose.yaml, then:
sax cmm pull web
sax cmm up --rollout`,
    },
    { kind: 'h2', text: 'How a rollout works' },
    {
      kind: 'steps',
      items: [
        { title: 'Start beside the old one', text: 'A new container for the changed service starts next to the old one, without host ports.' },
        { title: 'Wait until it is ready', text: 'With a healthcheck, ready means **healthy**. Without one, it must keep running for `--min-ready` seconds (default 5).' },
        { title: 'Take over the ports', text: 'The new container takes over the old one\'s published ports. The listener never closes, so no connection is refused.' },
        { title: 'Stop the old one', text: 'Only then does the old container stop.' },
      ],
    },
    {
      kind: 'p',
      text:
        'If the new container exits, turns unhealthy, or is not ready within `--rollout-timeout` seconds (default 120), it is removed, **the old one keeps serving**, and the command fails. A rollout leaves the project running in the background, as `-d` does.',
    },
    {
      kind: 'table',
      head: ['Flag', 'Default', 'Meaning'],
      rows: [
        ['`--rollout`', '', 'Update changed services start-first.'],
        ['`--rollout-timeout S`', '120', 'How long a new container gets to become ready.'],
        ['`--min-ready S`', '5', 'For services without a healthcheck: how long the new container must keep running.'],
      ],
    },
    { kind: 'h2', text: 'Give every service a healthcheck' },
    {
      kind: 'p',
      text:
        'The healthcheck is what makes a rollout safe: the port moves only once the app really answers. Without one, sax can only check that the container stays up for a few seconds.',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: 'compose.yaml',
      code: `services:
  db:
    image: postgres:17-alpine
    env_file: .env
    volumes: [pg:/var/lib/postgresql/data]
    healthcheck: {test: ["CMD", "pg_isready", "-U", "postgres"], interval: 5s, retries: 10}
    restart: unless-stopped
  web:
    image: registry.example.com/shop/web:1.4.2
    env_file: .env
    ports: ["127.0.0.1:8080:8080"]
    depends_on: {db: {condition: service_healthy}}
    healthcheck: {test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8080/healthz"], interval: 5s, retries: 5}
    restart: unless-stopped
volumes:
  pg: {}`,
    },
    { kind: 'h2', text: 'When sax updates stop-first' },
    {
      kind: 'p',
      text: 'Some services cannot safely run twice at once. sax updates these **stop-first** (old one stops, then the new one starts), even with `--rollout`:',
    },
    {
      kind: 'list',
      items: [
        '**Services that write to a volume or bind mount.** Two copies writing the same files could corrupt them. Read-only mounts do not count.',
        'Services with `network_mode: host`, `service:...` or `container:...`, and services whose network another service joins.',
        'Services with `deploy.update_config.order: stop-first`.',
      ],
    },
    {
      kind: 'p',
      text:
        'That is why the **database is updated stop-first**: two Postgres processes on one data directory would corrupt it. A database image change therefore means a short outage. Take a backup first with `sax cmm backup`.',
    },
    {
      kind: 'p',
      text: 'If you know a service that writes a volume can safely run twice, allow start-first explicitly:',
    },
    {
      kind: 'code',
      lang: 'yaml',
      code: `services:
  worker:
    image: registry.example.com/shop/worker:2.0
    volumes: [uploads:/data]
    deploy:
      update_config:
        order: start-first`,
    },
    { kind: 'h2', text: 'Ports survive engine restarts' },
    {
      kind: 'p',
      text:
        'On Linux under systemd, the engine keeps every published port\'s listening socket in the unit\'s **descriptor store**. When the engine restarts, crashes or is upgraded, systemd hands the sockets to the new engine, and containers keep running. New connections wait about a second instead of being refused. Connections open through the engine at that moment are closed, so a request in flight can fail once.',
    },
    {
      kind: 'list',
      items: [
        'Needs **systemd 254** or later (Ubuntu 24.04, Debian 13, Fedora 39 and later) to keep sockets across `systemctl restart` and package upgrades. Older systemd keeps them across crashes only.',
        '`systemctl stop sax-engine` closes them, as it should.',
        'Check it is active: `journalctl -u sax-engine | grep "kept in systemd"`.',
      ],
    },
    { kind: 'h2', text: 'Measured' },
    {
      kind: 'p',
      text: 'On an Ubuntu 24.04 VM with systemd 255, running web + Postgres at 10 requests per second throughout:',
    },
    {
      kind: 'table',
      head: ['Event', 'Failed requests', 'Longest gap between answers'],
      rows: [
        ['`sax cmm up --rollout` of web', '0', '0.1 s'],
        ['`systemctl restart sax-engine`', '0', '0.1 s'],
        ['engine killed (`SIGKILL`)', '0', '0.1 s'],
        ['engine upgrade (`install.sh` of a new build)', '0', '0.1 s'],
      ],
    },
    {
      kind: 'callout',
      tone: 'tip',
      text: 'Point your reverse proxy at the published port (here `127.0.0.1:8080`) and leave it alone: rollouts and engine upgrades never close it. See [Run in production](/guide/run-in-production).',
    },
  ],
};
