import { Page } from '../types';

export const monitoring: Page = {
  slug: 'monitoring',
  title: 'Monitoring and alerts',
  summary: 'Webhook alerts when containers, the engine, the disk or a backup fail, plus /health and /metrics endpoints.',
  blocks: [
    {
      kind: 'p',
      text:
        '`sax cm monitor` watches the sax engine from its own process. When something goes wrong it posts an alert to your webhooks, and it serves a health endpoint and Prometheus metrics. On a Linux server you run it as the `sax-monitor` systemd service.',
    },

    { kind: 'h2', text: 'What it alerts on' },
    {
      kind: 'list',
      items: [
        'A container that exits non-zero. Exits after `docker stop`, `kill` or `rm -f` do not count.',
        'A container that runs out of memory.',
        'A container that turns unhealthy, and again when it is healthy.',
        'A container that restarts in a loop: by default 3 deaths within 5 minutes.',
        'The engine not answering for 30 seconds, and again when it is back.',
        'Low disk on the filesystem of `/var/lib/sax`: under 10% or under 5 GiB free.',
        'A systemd unit that failed, such as a scheduled backup (see below).',
        'On a sax k cluster, once enabled (see below): a node NotReady, and Ready again; a pod in CrashLoopBackOff, killed for memory, or Pending for over 5 minutes; a failed Job.',
      ],
    },
    {
      kind: 'p',
      text:
        'There is at most one alert per container and kind every 5 minutes (the cooldown). Alerts held back in that time are counted and sent later as a summary. Held-back alerts are lost if the monitor restarts.',
    },

    { kind: 'h2', text: 'Set up the sax-monitor service' },
    {
      kind: 'p',
      text:
        'The engine tarball and the `sax-cm` package install `sax-monitor.service`, but do not enable it. Write the env file first, send a test alert, then enable the service.',
    },
    {
      kind: 'steps',
      items: [
        {
          title: 'Create the env file',
          text: 'It holds webhook tokens, so keep it mode `0600`.',
          lang: 'bash',
          code: `sudo install -d /etc/sax
sudo install -m 0600 /dev/null /etc/sax/monitor.env
sudoedit /etc/sax/monitor.env`,
        },
        {
          title: 'Send a test alert',
          text: '`sax cm monitor test` posts one alert to every webhook and exits 1 if one fails.',
          lang: 'bash',
          code: "sudo sh -c 'set -a; . /etc/sax/monitor.env; sax cm monitor test'",
        },
        {
          title: 'Enable the service',
          lang: 'bash',
          code: `sudo systemctl enable --now sax-monitor
journalctl -u sax-monitor`,
        },
      ],
    },
    {
      kind: 'p',
      text:
        'The service runs as a dynamic user in the `sax` group, so it can reach the engine socket. Its logs show a webhook\'s scheme and host only, never its path or query, so tokens in URLs stay out of the journal.',
    },

    { kind: 'h2', text: 'The env file' },
    {
      kind: 'p',
      text: 'Every line in `/etc/sax/monitor.env` is optional. Each variable also has a flag of the same name (`--webhook`, `--format`, `--project`, `--listen` and so on); `sax cm monitor --help` lists them.',
    },
    {
      kind: 'code',
      lang: 'sh',
      title: '/etc/sax/monitor.env',
      code: `# where alerts go: space- or comma-separated; FORMAT+URL sets one's format
SAX_MONITOR_WEBHOOK=https://hooks.example.com/services/REPLACE/ME
# json (default), slack (Slack, Mattermost, Discord's .../slack URL) or ntfy
SAX_MONITOR_FORMAT=slack
# only this compose project's containers (default: all)
#SAX_MONITOR_PROJECT=shop
# GET /health and /metrics; an empty value turns them off
#SAX_MONITOR_LISTEN=127.0.0.1:9419
#SAX_MONITOR_DOWN_AFTER=30s
#SAX_MONITOR_ROOT=/var/lib/sax
#SAX_MONITOR_DISK_MIN_PERCENT=10
#SAX_MONITOR_DISK_MIN_FREE=5GiB
#SAX_MONITOR_COOLDOWN=5m
#SAX_MONITOR_RESTART_COUNT=3
#SAX_MONITOR_RESTART_WINDOW=5m
# a sax k cluster: a kubeconfig, auto (sax k's admin kubeconfig) or off
#SAX_MONITOR_KUBECONFIG=off
#SAX_MONITOR_K_PENDING_AFTER=5m`,
    },
    {
      kind: 'table',
      head: ['Variable', 'Flag', 'Default', 'What it does'],
      rows: [
        ['`SAX_MONITOR_WEBHOOK`', '`--webhook`', 'none', 'Where alerts go. Space- or comma-separated; the flag repeats. `FORMAT+URL` sets one webhook\'s format.'],
        ['`SAX_MONITOR_FORMAT`', '`--format`', '`json`', 'The payload: `json`, `slack` (also Mattermost and Discord\'s `/slack` URL) or `ntfy`.'],
        ['`SAX_MONITOR_PROJECT`', '`--project`', 'all', 'Only alert on this compose project\'s containers.'],
        ['`SAX_MONITOR_LISTEN`', '`--listen`', '`127.0.0.1:9419`', 'Address for `GET /health` and `/metrics`. Empty turns them off.'],
        ['`SAX_MONITOR_DOWN_AFTER`', '`--down-after`', '`30s`', 'Alert when the engine has not answered for this long.'],
        ['`SAX_MONITOR_ROOT`', '`--root`', '`/var/lib/sax`', 'The engine\'s root; the disk check watches its filesystem.'],
        ['`SAX_MONITOR_DISK_MIN_PERCENT`', '`--disk-min-percent`', '`10`', 'Alert below this percentage free (`0`: off).'],
        ['`SAX_MONITOR_DISK_MIN_FREE`', '`--disk-min-free`', '`5GiB`', 'Alert below this much free (`0`: off).'],
        ['`SAX_MONITOR_COOLDOWN`', '`--cooldown`', '`5m`', 'At most one alert per container and kind in this time; the rest are counted.'],
        ['`SAX_MONITOR_RESTART_COUNT`', '`--restart-count`', '`3`', 'Deaths of one container within the window that make a restart loop (`0`: off).'],
        ['`SAX_MONITOR_RESTART_WINDOW`', '`--restart-window`', '`5m`', 'The restart-loop window.'],
        ['`SAX_MONITOR_KUBECONFIG`', '`--kubeconfig`', '`off`', 'A sax k cluster to watch: a kubeconfig file, `auto` (sax k\'s admin kubeconfig, `/var/lib/sax/k/admin.kubeconfig` or `~/.sax/k/admin.kubeconfig`, when there is one) or `off`.'],
        ['`SAX_MONITOR_K_PENDING_AFTER`', '`--k-pending-after`', '`5m`', 'Alert on a cluster pod still Pending after this long.'],
        ['`SAX_ENGINE_SOCK`', '`--engine`', '`/run/sax/engine.sock`', 'The engine\'s Docker API socket.'],
      ],
    },

    { kind: 'h2', text: 'Cluster alerts' },
    {
      kind: 'p',
      text:
        'With `--kubeconfig` set (a file, or `auto` for sax k\'s admin kubeconfig on a sax k server) the monitor also watches the cluster, through `sax k` and the cluster\'s API: its nodes, and the pods and Jobs of every namespace. It follows them with watches, so an alert goes out as soon as the cluster reports the change, and it reconnects with backoff when a watch ends. Each problem alerts once when it appears, not again while it lasts; a pod Pending too long is checked every 30 seconds. The alerts carry `object` (`node/NAME`, `pod/NAMESPACE/NAME`, `job/NAMESPACE/NAME`) and the container, and go through the same cooldown and webhooks.',
    },
    {
      kind: 'table',
      head: ['Kind', 'Severity', 'When'],
      rows: [
        ['`node_not_ready`', 'critical', 'A node\'s Ready condition turns False or Unknown.'],
        ['`node_ready`', 'resolved', 'That node is Ready again.'],
        ['`crash_loop`', 'critical', 'A pod\'s container is in CrashLoopBackOff.'],
        ['`pod_oom`', 'critical', 'A pod\'s container was killed for memory (OOMKilled), once per kill.'],
        ['`pod_pending`', 'warning', 'A pod is still Pending after `--k-pending-after`, with the scheduler\'s reason.'],
        ['`job_failed`', 'critical', 'A Job failed (its backoff limit or deadline).'],
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm monitor --kubeconfig /etc/sax/cluster.kubeconfig --webhook https://ntfy.example.com/cluster
sax cm monitor --kubeconfig off      # the engine only`,
    },

    { kind: 'h2', text: 'Webhook formats' },
    {
      kind: 'p',
      text:
        '`SAX_MONITOR_FORMAT` sets the format for every webhook. To mix formats, prefix each URL with its format and a `+`:',
    },
    {
      kind: 'code',
      lang: 'sh',
      code: `SAX_MONITOR_WEBHOOK=slack+https://hooks.slack.com/services/…
SAX_MONITOR_WEBHOOK=ntfy+https://ntfy.sh/your-topic
SAX_MONITOR_WEBHOOK=json+https://alerts.example.com/hook slack+https://hooks.slack.com/services/…`,
    },
    {
      kind: 'list',
      items: [
        '**json:** the default; a plain JSON body for your own receiver.',
        '**slack:** Slack incoming webhooks, Mattermost, and Discord through its `.../slack` URL.',
        '**ntfy:** an ntfy topic URL, such as `https://ntfy.sh/your-topic`.',
      ],
    },

    { kind: 'h2', text: 'Health and metrics' },
    {
      kind: 'list',
      items: [
        '`GET http://127.0.0.1:9419/health` answers 200 with JSON (the engine, running, unhealthy and restarting containers, the disk), or 503 when the engine is down, a watched container is unhealthy or the disk is low. Point an uptime checker at it.',
        '`GET /metrics` serves Prometheus text.',
      ],
    },
    {
      kind: 'table',
      head: ['Metric', 'Meaning'],
      rows: [
        ['`sax_engine_up`', 'whether the engine answers'],
        ['`sax_containers{state}`', 'containers by state'],
        ['`sax_containers_unhealthy`', 'unhealthy containers'],
        ['`sax_disk_free_bytes`, `sax_disk_total_bytes`', 'space on the engine root\'s filesystem'],
        ['`sax_disk_low`', 'whether free space under the engine root is below the limit'],
        ['`sax_monitor_alerts_sent_total`', 'alerts delivered to a webhook'],
        ['`sax_monitor_alerts_failed_total`', 'alerts a webhook did not take after retries'],
        ['`sax_monitor_alerts_dropped_total`', 'alerts dropped because a webhook queue was full'],
        ['`sax_monitor_alerts_suppressed_total`', 'alerts held back by the rate limit'],
      ],
    },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'Keep it on loopback',
      text: 'The endpoint has no TLS and no authentication. Keep it on `127.0.0.1` and reach it from outside only through a reverse proxy or tunnel with authentication, as shown in [Run in production](/guide/run-in-production).',
    },

    { kind: 'h2', text: 'Alerts for failed units' },
    {
      kind: 'p',
      text:
        'New in v1.19.1: a backup unit written by `sax cmm systemd --backup` has `OnFailure=sax-alert@%n.service`. When the backup still fails after its retries, systemd starts `sax-alert@<unit>.service`, which posts a critical `unit_failed` alert to the same webhooks, read from `/etc/sax/monitor.env`. Without a webhook it only logs. `sax-alert@` is a system unit, so `--user` backup units retry but do not alert.',
    },
    {
      kind: 'p',
      text: 'The template unit runs `sax cm monitor unit-failed UNIT`. You can run that by hand too, with the usual flags or environment:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `# test the whole path: systemd -> sax-alert@ -> your webhooks
sudo systemctl start sax-alert@test.service

# or send the alert directly
sax cm monitor unit-failed --webhook https://hooks.example.com/… sax-cmm-shop-backup.service`,
    },
    {
      kind: 'p',
      text: 'Backup scheduling and retries are explained in [Backups and restore](/guide/backups-restore).',
    },
  ],
};
