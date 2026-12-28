# Runbook: a canary stack on sax

How to run one compose stack (web + database) in production on a Linux server with the native sax engine, behind your own reverse proxy. The stack is a **canary**: it can be lost, and it tells us how stable sax is under real use. Background and design: [docs/plan/sax-canary.md](plan/sax-canary.md).

Needs the first release that ships the Linux engine packages (v1.19.0 or later), with these merged: #82 (packages), #83 (ports across engine restarts), #84 (`up --rollout`), #85 (`sax cm monitor`), #86 (volume backup).

## 1. The server

- **OS:** Ubuntu 24.04 or Debian 13, amd64 or arm64. Fedora and Arch work too. **systemd 254 or later** is needed so published ports stay open while the engine restarts (`systemctl --version`).
- **Packages:** `sudo apt install containerd iptables curl`. Docker can stay installed: sax has its own namespace, networks and sockets.
- **Firewall:** sax publishes ports with ordinary sockets, so `ufw`/`nftables` rules apply to them (unlike Docker, whose iptables rules bypass ufw). Still bind the app to loopback (below) so only your proxy reaches it.

## 2. Install

```sh
v=v1.19.0; arch=amd64   # or arm64
base=https://github.com/ASCtheone/sax/releases/download/$v
curl -fsSLO "$base/sax-engine-linux-$arch.tar.gz"
curl -fsSLO "$base/SHA256SUMS"
sha256sum --ignore-missing -c SHA256SUMS
mkdir sax-engine && tar -xzf "sax-engine-linux-$arch.tar.gz" -C sax-engine --strip-components=1
sudo ./sax-engine/install.sh
sudo usermod -aG sax "$USER"   # then log in again; the sax group is equivalent to root
```

Check it: `systemctl is-active sax-engine` and `journalctl -u sax-engine | grep "kept in systemd"` (the second line confirms ports survive restarts).

On a server, keep sax updated through releases (section 6), not `sax update`.

## 3. Deploy the stack

Put the project in its own directory, e.g. `/srv/shop/compose.yaml`. Production checklist for the compose file:

```yaml
services:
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
  pg: {}
```

- **Every service gets `restart: unless-stopped` and a `healthcheck`.** The restart policy brings crashed containers back; the healthcheck gates rolling updates and feeds alerts.
- Point your reverse proxy at `127.0.0.1:8080` (below). Nothing else needs to change in it for rollouts or engine upgrades: the port never closes. A request in flight at the moment the engine restarts can fail once (section 6).

### Your proxy

**nginx** (on the same host):

```nginx
upstream shop { server 127.0.0.1:8080; keepalive 16; }   # one server: nginx never marks it down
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
}
```

**Caddy** (on the same host; it gets the certificate itself):

```caddyfile
shop.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Don't add active `health_uri` checks with a single upstream: during a database restart they would mark it down and answer 503 for longer than the outage.

**Cloudflare Tunnel** (`cloudflared` on the same host; no inbound port needs to be open, so the firewall can close 80 and 443):

```yaml
# /etc/cloudflared/config.yml
tunnel: <tunnel-id>
credentials-file: /etc/cloudflared/<tunnel-id>.json
ingress:
  - hostname: shop.example.com
    service: http://127.0.0.1:8080
  - service: http_status:404
```

To let an external uptime checker see sax's own health (section 5), publish `http://127.0.0.1:9419` the same way under a separate hostname, behind authentication (Cloudflare Access, or `basic_auth` in Caddy / `auth_basic` in nginx): it has none of its own.

Bring it up, and make it start at boot with a daily backup:

```sh
cd /srv/shop
sax cmm up -d --wait
sudo sax cmm systemd -o /etc/systemd/system --backup daily --backup-dir /var/backups/sax --keep 14
sudo systemctl daemon-reload && sudo systemctl enable --now sax-cmm-shop sax-cmm-shop-backup.timer
```

Check that neither unit has `Requires=sax-engine.service`; both should have `Wants=`. Units written before v1.19.0 required the engine, so every engine restart stopped and restarted the whole stack. Backup units written before v1.19.1 required it too, so an engine restart killed a running backup. Regenerate old units with the command above.

## 4. Update the app without downtime

```sh
cd /srv/shop
# change the image tag in compose.yaml (or rebuild with --build)
sax cmm pull web
sax cmm up --rollout
```

`--rollout` starts the new `web` container beside the old one, waits until it is **healthy**, moves the published port to it (the listener never closes), then stops the old one. If the new container fails its healthcheck within `--rollout-timeout` (120 s), it is removed and the old one keeps serving; the command fails.

The **database is updated stop-first**: two Postgres processes on one data directory would corrupt it. A database image change therefore means a short outage. Take a backup first (`sax cmm backup`).

## 5. Alerts and health

```sh
sudo install -d /etc/sax
sudo tee /etc/sax/monitor.env >/dev/null <<'EOF'
SAX_MONITOR_WEBHOOK=slack+https://hooks.slack.com/services/…   # or json+URL, ntfy+https://ntfy.sh/your-topic
SAX_MONITOR_PROJECT=shop
EOF
sudo chmod 600 /etc/sax/monitor.env
sudo systemctl enable --now sax-monitor
set -a; . /etc/sax/monitor.env; set +a; sax cm monitor test   # a test alert must arrive
```

Alerts: a container exiting non-zero, OOM, unhealthy (and healthy again), restart loops, the engine down for 30 s (and back), the disk under 10% or 5 GiB free. One alert per container and kind every 5 minutes.

`http://127.0.0.1:9419/health` answers 200, or 503 when the engine is down, a container is unhealthy or the disk is low: point an external uptime checker at it through your proxy (section 3, with authentication) or at the app's own `/healthz`. `/metrics` is Prometheus text.

## 6. Upgrade sax itself

Download the new release as in section 2, then `sudo ./sax-engine/install.sh`. The engine restarts; **containers keep running and published ports stay open**: new connections wait about a second for the new engine instead of being refused. Connections open at that moment through the engine are closed: a request in flight then fails once.

Roll back the same way with the previous release's tarball.

## 7. Backups and restore

The timer writes `/var/backups/sax/shop/<volume>-<UTC>.tar.gz` daily and keeps 14. A backup pauses the containers using the volume while it is read (about half a second for a small database), so the copy is consistent: Postgres recovers from it as after a power cut.

- **A failed backup is retried** every 2 minutes, at most 4 starts an hour. If the last try fails too, `sax-alert@` posts a critical `unit_failed` alert to the webhooks in `/etc/sax/monitor.env`, the same ones the monitor uses. To test that path: `sudo systemctl start sax-alert@test.service`.
- **Check the backups exist:** `ls -lt /var/backups/sax/shop | head` and `systemctl list-timers 'sax-cmm-*'`.
- **Copy them off the server** (`rclone`, `restic`, `rsync`). A backup on the same disk is not a backup.
- Also keep a logical dump for portability: `sax cmm exec -T db pg_dumpall -U postgres | gzip > /var/backups/sax/shop/dump-$(date -u +%F).sql.gz`.

**Restore** (tested; the app is down while the database restarts):

```sh
cd /srv/shop
sax cmm stop
sax cmm restore --replace pg /var/backups/sax/shop/shop_pg-20261224T000000Z.tar.gz
sax cmm up -d --wait
```

**Practise a restore once during the canary week.**

## 8. The way back to Docker

The stack is a plain compose project, so Docker can take it over:

```sh
cd /srv/shop && sax cmm backup -o /tmp/move && sax cmm down
docker compose up --no-start                      # creates the volumes
docker run --rm -v shop_pg:/v -v /tmp/move/shop:/b alpine sh -c 'cd /v && tar -xzf /b/shop_pg-*.tar.gz'
docker compose up -d
```

## 9. During the canary week

Watch, and note anything odd in the canary issue:

- `journalctl -u sax-engine -p warning --since today`
- `sax cmm ps` (restarts, health), `df -h /var/lib/sax` (disk)
- the engine's memory: `systemctl status sax-engine` (Memory line); it should stay flat
- the alerts channel

**Measured before release** (Ubuntu 24.04 VM, systemd 255, web + Postgres, 10 requests/s throughout):

| Event | Failed requests | Longest gap between answers |
|---|---|---|
| `systemctl restart sax-engine` | 0 | 0.1 s |
| engine killed (`SIGKILL`) | 0 | 0.1 s |
| engine upgrade (`install.sh` of a new build) | 0 | 0.1 s |
| `sax cmm up --rollout` of web | 0 | 0.1 s |
| `sax cmm backup` (database paused) | 0 | 0.4 s |
| web container killed (restart policy) | 2 | 0.1 s |
| Postgres killed (restart policy) | 3 | 0.1 s |
| host reboot | (down during the reboot) | answering 4 s after it, data intact |
| restore of the database | 1 | 5 s |

## 10. Known limits

- Connections open through the engine close when it restarts (new ones wait instead of failing).
- A database (anything writing a volume) is updated stop-first.
- Alerts held back by the rate limit are lost if the monitor restarts.
- Backups are crash-consistent copies; keep `pg_dump` too.
- UDP ports can't be published yet (TCP only).
- One host, no clustering or failover.
