import { Page } from '../types';

export const backupsRestore: Page = {
  slug: 'backups-restore',
  title: 'Backups and restore',
  summary: 'Back up every volume of a compose project, on a schedule, and restore it when you need to.',
  blocks: [
    {
      kind: 'p',
      text:
        '`sax cmm backup` writes each named volume of a compose project to a `.tar.gz` archive, and `sax cmm restore` fills a volume from one. With `sax cmm systemd --backup` the backup runs on a schedule, is retried when it fails, and alerts you when it keeps failing. For a single volume outside a project, see [Volumes](/guide/volumes).',
    },

    { kind: 'h2', text: 'Back up a project' },
    {
      kind: 'p',
      text: 'Run it in the project directory, like any other `sax cmm` command:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd /srv/shop
sax cmm backup                          # into ./backups/
sax cmm backup -o /var/backups/sax      # into another directory
sax cmm backup -o /var/backups/sax --keep 14`,
    },
    {
      kind: 'table',
      head: ['Flag', 'Default', 'What it does'],
      rows: [
        ['`-o DIR`', '`backups/` in the project directory', 'Where the archives go.'],
        ['`--keep N`', '`7`', 'Keep the newest N archives of each volume and delete older ones. `0` keeps them all.'],
        ['`--no-pause`', 'off', 'Leave the containers running while their volume is read.'],
      ],
    },
    {
      kind: 'p',
      text: 'Each volume becomes one archive, named by project, volume and UTC time:',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `DIR/<project>/<volume>-<UTC time>.tar.gz

/var/backups/sax/shop/shop_pg-20261224T000000Z.tar.gz`,
    },
    {
      kind: 'p',
      text:
        'Running containers that mount a volume are paused while it is read, then unpaused, whatever happens. For a small database that takes about half a second. The result is a crash-consistent copy, like the disk after a power cut, which a database such as Postgres recovers from. Archives are written with mode `0600`.',
    },

    { kind: 'h2', text: 'Restore a volume' },
    {
      kind: 'p',
      text:
        '`sax cmm restore VOLUME FILE` fills a volume from an archive. The volume can be given by its compose name (`pg`) or its full name (`shop_pg`).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd /srv/shop
sax cmm stop
sax cmm restore --replace pg /var/backups/sax/shop/shop_pg-20261224T000000Z.tar.gz
sax cmm up -d --wait`,
    },
    {
      kind: 'p',
      text: 'A restore refuses to run when it could lose data by accident:',
    },
    {
      kind: 'list',
      items: [
        'while the project runs: stop it first with `sax cmm stop`;',
        'into a volume that already has data, unless you pass `--replace`.',
      ],
    },
    {
      kind: 'p',
      text: 'The new data is swapped in only once the whole archive is in. A restore that fails leaves the volume as it was.',
    },

    { kind: 'h2', text: 'Scheduled backups' },
    {
      kind: 'p',
      text:
        '`sax cmm systemd --backup` writes, next to the project\'s boot unit, a backup service and a timer that runs it. Pick a schedule: `daily`, `hourly`, `weekly`, `monthly`, or any systemd `OnCalendar` expression.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd /srv/shop
sudo sax cmm systemd -o /etc/systemd/system --backup daily --backup-dir /var/backups/sax --keep 14
sudo systemctl daemon-reload && sudo systemctl enable --now sax-cmm-shop sax-cmm-shop-backup.timer`,
    },
    {
      kind: 'code',
      lang: 'bash',
      title: 'Other schedules',
      code: `sudo sax cmm systemd -o /etc/systemd/system --backup hourly --backup-dir /var/backups/sax
sudo sax cmm systemd -o /etc/systemd/system --backup '*-*-* 03:30:00' --backup-dir /var/backups/sax`,
    },
    {
      kind: 'p',
      text:
        '`--backup-dir` and `--keep` work only together with `--backup`. Without `-o` the units are printed instead of written. The timer has `Persistent=true`, so a run missed while the host was off happens at the next boot.',
    },
    { kind: 'h3', text: 'Retries and alerts (v1.19.1)' },
    {
      kind: 'list',
      items: [
        'The backup service **wants** the engine (`Wants=sax-engine.service`) instead of requiring it, so an engine restart no longer kills a running backup.',
        'A failed backup is **retried every 2 minutes**, at most 4 starts an hour.',
        'If the last try fails too, `OnFailure=sax-alert@%n.service` posts a critical `unit_failed` alert to the webhooks in `/etc/sax/monitor.env`, the same ones `sax-monitor` uses. This is for system units; a `--user` unit retries but does not alert. See [Monitoring and alerts](/guide/monitoring).',
      ],
    },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'Regenerate units written before v1.19.1',
      text: 'Older backup units required the engine and had no retries or alerts. Run the `sax cmm systemd` command again, then `sudo systemctl daemon-reload`. Test the alert path with `sudo systemctl start sax-alert@test.service`.',
    },

    { kind: 'h2', text: 'Check that backups exist' },
    {
      kind: 'code',
      lang: 'bash',
      code: `ls -lt /var/backups/sax/shop | head      # the newest archives
systemctl list-timers 'sax-cmm-*'          # when the timer ran and runs next
journalctl -u sax-cmm-shop-backup          # the last runs`,
    },

    { kind: 'h2', text: 'Copy backups off the host' },
    {
      kind: 'p',
      text:
        'A backup on the same disk is not a backup. Copy the directory to another machine or to object storage with a tool such as `rclone`, `restic` or `rsync`.',
    },

    { kind: 'h2', text: 'Keep a logical dump too' },
    {
      kind: 'p',
      text:
        'Volume archives are crash-consistent copies tied to the database\'s on-disk format. A logical dump is portable across versions and tools. For Postgres:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: 'sax cmm exec -T db pg_dumpall -U postgres | gzip > /var/backups/sax/shop/dump-$(date -u +%F).sql.gz',
    },

    { kind: 'h2', text: 'Practise a restore' },
    {
      kind: 'p',
      text: 'A backup you have never restored is a guess. Practise once, at a quiet time; the app is down while the database restarts.',
    },
    {
      kind: 'steps',
      items: [
        {
          title: 'Take a fresh backup',
          lang: 'bash',
          code: 'cd /srv/shop && sax cmm backup -o /var/backups/sax',
        },
        {
          title: 'Stop the project',
          lang: 'bash',
          code: 'sax cmm stop',
        },
        {
          title: 'Restore the newest archive',
          lang: 'bash',
          code: 'sax cmm restore --replace pg "$(ls -t /var/backups/sax/shop/shop_pg-*.tar.gz | head -1)"',
        },
        {
          title: 'Start it and check',
          text: 'Wait for the healthchecks, then check the app and its data.',
          lang: 'bash',
          code: `sax cmm up -d --wait
sax cmm ps`,
        },
      ],
    },
  ],
};
