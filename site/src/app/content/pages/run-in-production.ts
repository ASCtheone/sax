import { Page } from '../types';

export const runInProduction: Page = {
  slug: 'run-in-production',
  title: 'Run in production',
  summary: 'Run a compose stack on one Linux server with the native sax engine, behind your own reverse proxy.',
  blocks: [
    {
      kind: 'p',
      text:
        'This page walks you through running one compose stack, a web app and its database, on a Linux server with the native sax engine. Your own reverse proxy sits in front. It covers preparing the host, deploying, starting at boot, updating without downtime, alerts, backups and upgrades, and it ends with the known limits.',
    },

    { kind: 'h2', text: 'What is supported' },
    {
      kind: 'list',
      items: [
        '**One Linux host** running the native engine (no machine VM). There is no clustering or failover.',
        'sax **v1.19.0 or later**: the first releases that ship the Linux engine packages. Use v1.19.1 or later for the backup retries and failure alerts described below.',
        'A plain compose project (`compose.yaml`), so Docker can take it over again if you need to go back.',
      ],
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'Start with a canary',
      text: 'Start with a stack you can afford to lose. It tells you how sax behaves under your real load before you move anything important.',
    },

    { kind: 'h2', text: 'Prepare the host' },
    {
      kind: 'list',
      items: [
        '**OS:** Ubuntu 24.04 or Debian 13, amd64 or arm64. Fedora and Arch work too.',
        '**systemd 254 or later**, so published ports stay open while the engine restarts. Check with `systemctl --version`.',
        '**Packages:** `sudo apt install containerd iptables curl`. Docker can stay installed: sax has its own namespace, networks and sockets.',
        '**Firewall:** sax publishes ports with ordinary sockets, so your `ufw` or `nftables` rules apply to them (unlike Docker, whose iptables rules bypass ufw). Still bind the app to loopback so only your proxy reaches it.',
      ],
    },

    { kind: 'h2', text: 'Install sax' },
    {
      kind: 'code',
      lang: 'bash',
      code: `v=v1.19.1; arch=amd64   # or arm64
base=https://github.com/ASCtheone/sax/releases/download/$v
curl -fsSLO "$base/sax-engine-linux-$arch.tar.gz"
curl -fsSLO "$base/SHA256SUMS"
sha256sum --ignore-missing -c SHA256SUMS
mkdir sax-engine && tar -xzf "sax-engine-linux-$arch.tar.gz" -C sax-engine --strip-components=1
sudo ./sax-engine/install.sh
sudo usermod -aG sax "$USER"   # then log in again; the sax group is equivalent to root`,
    },
    {
      kind: 'p',
      text:
        'Check it with `systemctl is-active sax-engine`, then `journalctl -u sax-engine | grep "kept in systemd"`. That second line confirms that ports survive engine restarts. On a server, update sax through releases (see below), not with `sax update`. The deb and rpm packages work too; see [Installation](/guide/installation).',
    },

    { kind: 'h2', text: 'Deploy the stack' },
    {
      kind: 'p',
      text: 'Put the project in its own directory, for example `/srv/shop/compose.yaml`. A production-ready compose file looks like this:',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: '/srv/shop/compose.yaml',
      code: `services:
  db:
    image: postgres:17-alpine          # pin versions
    env_file: .env                     # secrets in a 0600 file, not in compose.yaml
    volumes: [pg:/var/lib/postgresql/data]
    healthcheck: {test: ["CMD", "pg_isready", "-U", "postgres"], interval: 5s, retries: 10}
    restart: unless-stopped
  web:
    image: registry.example.com/shop/web:1.4.2
    env_file: .env
    ports: ["127.0.0.1:8080:8080"]     # loopback: only the proxy on this host reaches it
    depends_on: {db: {condition: service_healthy}}
    healthcheck: {test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8080/healthz"], interval: 5s, retries: 5}
    restart: unless-stopped
volumes:
  pg: {}`,
    },
    {
      kind: 'list',
      items: [
        '**Give every service `restart: unless-stopped` and a `healthcheck`.** The restart policy brings crashed containers back. The healthcheck gates rolling updates and feeds alerts.',
        'Pin image versions, and keep secrets in a `0600` env file.',
        'Publish the app on `127.0.0.1` and point your proxy at `127.0.0.1:8080`. Nothing in the proxy needs to change for rollouts or engine upgrades, because the port never closes.',
      ],
    },

    { kind: 'h2', text: 'Your reverse proxy' },
    { kind: 'h3', text: 'nginx' },
    { kind: 'p', text: 'On the same host:' },
    {
      kind: 'code',
      lang: 'nginx',
      code: `upstream shop { server 127.0.0.1:8080; keepalive 16; }   # one server: nginx never marks it down
server {
    server_name shop.example.com;
    # listen 443 ssl; ssl_certificate …   (as you have it today)
    location / {
        proxy_pass http://shop;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}`,
    },
    { kind: 'h3', text: 'Caddy' },
    { kind: 'p', text: 'On the same host. Caddy gets the certificate itself.' },
    {
      kind: 'code',
      lang: 'caddy',
      code: `shop.example.com {
    reverse_proxy 127.0.0.1:8080
}`,
    },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'No active health checks with one upstream',
      text: 'Do not add active `health_uri` checks with a single upstream. During a database restart they would mark the app down and answer 503 for longer than the outage itself.',
    },
    { kind: 'h3', text: 'Cloudflare Tunnel' },
    {
      kind: 'p',
      text: 'Run `cloudflared` on the same host. No inbound port needs to be open, so the firewall can close 80 and 443.',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: '/etc/cloudflared/config.yml',
      code: `tunnel: <tunnel-id>
credentials-file: /etc/cloudflared/<tunnel-id>.json
ingress:
  - hostname: shop.example.com
    service: http://127.0.0.1:8080
  - service: http_status:404`,
    },
    {
      kind: 'p',
      text:
        'To let an external uptime checker see sax\'s own health endpoint, publish `http://127.0.0.1:9419` the same way under a separate hostname, behind authentication (Cloudflare Access, `basic_auth` in Caddy or `auth_basic` in nginx). The endpoint has no authentication of its own.',
    },

    { kind: 'h2', text: 'Start at boot, with daily backups' },
    {
      kind: 'p',
      text:
        'Bring the stack up, then let `sax cmm systemd` write a unit that brings it up at boot, plus a backup service and timer.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd /srv/shop
sax cmm up -d --wait
sudo sax cmm systemd -o /etc/systemd/system --backup daily --backup-dir /var/backups/sax --keep 14
sudo systemctl daemon-reload && sudo systemctl enable --now sax-cmm-shop sax-cmm-shop-backup.timer`,
    },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'Check Wants=, not Requires=',
      text: 'Neither unit may have `Requires=sax-engine.service`; both should have `Wants=`. Units written before v1.19.0 required the engine, so every engine restart stopped and restarted the whole stack. Backup units written before v1.19.1 required it too, so an engine restart killed a running backup. Regenerate old units with the command above.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: 'grep -H "sax-engine" /etc/systemd/system/sax-cmm-shop*.service',
    },
    {
      kind: 'p',
      text: 'The backup side is covered in [Backups and restore](/guide/backups-restore).',
    },

    { kind: 'h2', text: 'Update the app without downtime' },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd /srv/shop
# change the image tag in compose.yaml (or rebuild with --build)
sax cmm pull web
sax cmm up --rollout`,
    },
    {
      kind: 'p',
      text:
        '`--rollout` starts the new `web` container beside the old one and waits until it is **healthy**. It then moves the published port to it (the listener never closes) and stops the old one. If the new container fails its healthcheck within `--rollout-timeout` (120 seconds by default), it is removed, the old one keeps serving, and the command fails.',
    },
    {
      kind: 'p',
      text:
        'The **database is updated stop-first**: two Postgres processes on one data directory would corrupt it. A database image change therefore means a short outage. Take a backup first with `sax cmm backup`. Details in [Rollouts](/guide/compose-rollout).',
    },

    { kind: 'h2', text: 'Alerts and health' },
    {
      kind: 'p',
      text:
        'Enable the `sax-monitor` service so you hear about crashed containers, unhealthy services, a down engine or a full disk. It also serves `http://127.0.0.1:9419/health` for uptime checkers. Setup and every setting are in [Monitoring and alerts](/guide/monitoring).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sudo install -d /etc/sax
sudo tee /etc/sax/monitor.env >/dev/null <<'EOF'
SAX_MONITOR_WEBHOOK=slack+https://hooks.slack.com/services/…   # or json+URL, ntfy+https://ntfy.sh/your-topic
SAX_MONITOR_PROJECT=shop
EOF
sudo chmod 600 /etc/sax/monitor.env
sudo systemctl enable --now sax-monitor
set -a; . /etc/sax/monitor.env; set +a; sax cm monitor test   # a test alert must arrive`,
    },

    { kind: 'h2', text: 'Upgrade sax itself' },
    {
      kind: 'p',
      text:
        'Download the new release as in the install step, then run `sudo ./sax-engine/install.sh`. The engine restarts. **Containers keep running and published ports stay open**: new connections wait about a second for the new engine instead of being refused. Connections open through the engine at that moment are closed, so a request in flight then can fail once.',
    },
    {
      kind: 'p',
      text: 'Roll back the same way, with the previous release\'s tarball.',
    },

    { kind: 'h2', text: 'What survives what' },
    {
      kind: 'p',
      text: 'Measured before release on an Ubuntu 24.04 VM with systemd 255, web plus Postgres, at 10 requests per second throughout:',
    },
    {
      kind: 'table',
      head: ['Event', 'Failed requests', 'Longest gap between answers'],
      rows: [
        ['`systemctl restart sax-engine`', '0', '0.1 s'],
        ['engine killed (`SIGKILL`)', '0', '0.1 s'],
        ['engine upgrade (`install.sh` of a new build)', '0', '0.1 s'],
        ['`sax cmm up --rollout` of web', '0', '0.1 s'],
        ['`sax cmm backup` (database paused)', '0', '0.4 s'],
        ['web container killed (restart policy)', '2', '0.1 s'],
        ['Postgres killed (restart policy)', '3', '0.1 s'],
        ['host reboot', 'down during the reboot', 'answering 4 s after it, data intact'],
        ['restore of the database', '1', '5 s'],
      ],
    },

    { kind: 'h2', text: 'Going back to Docker' },
    {
      kind: 'p',
      text: 'The stack is a plain compose project, so Docker can take it over. Back up the volumes, stop the project, and load the archives into Docker\'s volumes:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd /srv/shop && sax cmm backup -o /tmp/move && sax cmm down
docker compose up --no-start                      # creates the volumes
docker run --rm -v shop_pg:/v -v /tmp/move/shop:/b alpine sh -c 'cd /v && tar -xzf /b/shop_pg-*.tar.gz'
docker compose up -d`,
    },

    { kind: 'h2', text: 'Known limits' },
    {
      kind: 'list',
      items: [
        'Connections open through the engine close when it restarts. New ones wait instead of failing.',
        'A database, or anything else writing a volume, is updated stop-first.',
        'Alerts held back by the rate limit are lost if the monitor restarts.',
        'Backups are crash-consistent copies. Keep a `pg_dump` too.',
        'UDP ports cannot be published yet (TCP only).',
        'One host: no clustering or failover.',
      ],
    },

    { kind: 'h2', text: 'Checklist' },
    {
      kind: 'list',
      items: [
        'systemd 254 or later; `containerd` and `iptables` installed.',
        'sax v1.19.1 or later installed from a release, its download checked against `SHA256SUMS`.',
        '`journalctl -u sax-engine | grep "kept in systemd"` prints a line.',
        'Every service has `restart: unless-stopped` and a `healthcheck`; images are pinned; secrets are in a `0600` env file.',
        'The app is published on `127.0.0.1` only; the proxy points at it.',
        '`sax-cmm-<project>` and its backup timer are enabled, and both units use `Wants=sax-engine.service`.',
        '`sax-monitor` is enabled and `sax cm monitor test` delivered an alert.',
        'Backups exist, are copied off the host, and you have practised a restore once.',
        'You watch `journalctl -u sax-engine -p warning --since today`, `sax cmm ps`, `df -h /var/lib/sax` and the engine\'s memory in `systemctl status sax-engine`.',
      ],
    },
  ],
};
