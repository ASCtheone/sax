import { Page } from '../types';

export const volumes: Page = {
  slug: 'volumes',
  title: 'Volumes',
  summary: 'Back up a volume to a tar.gz and restore it, with paused containers and atomic restores.',
  blocks: [
    {
      kind: 'p',
      text:
        'Named volumes hold the data you care about: databases, uploads, caches. `sax cm volume` copies a volume\'s files out to an archive and fills a volume back from one. It works on any volume of the engine, compose or not. For every volume of a compose project at once, see [Backups and restore](/guide/backups-restore).',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `sax cm volume backup VOLUME [-o FILE|-] [--no-pause] [--machine NAME]
sax cm volume restore VOLUME FILE|- [--replace] [--machine NAME]`,
    },
    { kind: 'h2', text: 'Back up a volume' },
    {
      kind: 'p',
      text:
        '`backup` writes the volume\'s files, with their owners, modes, symlinks and hard links, to an archive.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm volume backup pgdata                                  # ./pgdata-<UTC time>.tar.gz
sax cm volume backup pgdata -o /srv/backups/pgdata.tar.gz
sax cm volume backup pgdata -o pgdata.tar                    # a plain tar
sax cm volume backup pgdata -o - | ssh backup-host 'cat > pgdata.tar.gz'`,
    },
    {
      kind: 'list',
      items: [
        '**Format.** A tar.gz, or a plain tar when `FILE` ends in `.tar`.',
        '**Default name.** Without `-o`, the file is `VOLUME-<UTC time>.tar.gz` in the current directory.',
        '**Standard output.** `-o -` streams the archive to stdout. The summary then goes to stderr.',
        '**Safe writes.** The file is written through a temporary file with mode `0600`, and only takes its name once the whole archive has arrived and checked out. A failed backup never leaves a half-written file under the real name.',
      ],
    },
    { kind: 'h3', text: 'Paused containers' },
    {
      kind: 'p',
      text:
        'The running containers that mount the volume are **paused** while it is read, and unpaused afterwards whatever happens. That gives a crash-consistent copy: a database sees it as it would after a power cut, which it knows how to recover from. For a small database the pause is about half a second.',
    },
    {
      kind: 'p',
      text:
        '`--no-pause` leaves the containers running. Use it for data that cannot change mid-copy, or when a short pause is worse than a possibly inconsistent copy.',
    },
    {
      kind: 'callout',
      tone: 'tip',
      text: 'Crash-consistent is not the same as a logical dump. For databases, keep a `pg_dump` (or your database\'s equivalent) as well, and copy archives off the host.',
    },
    { kind: 'h2', text: 'Restore a volume' },
    {
      kind: 'p',
      text: '`restore` fills a volume from a backup, either a tar or a tar.gz. `-` reads the archive from stdin.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm volume restore pgdata-new /srv/backups/pgdata.tar.gz
docker stop db
sax cm volume restore --replace pgdata /srv/backups/pgdata.tar.gz
ssh backup-host 'cat pgdata.tar.gz' | sax cm volume restore pgdata -`,
    },
    {
      kind: 'p',
      text: 'It refuses, and changes nothing, in two cases:',
    },
    {
      kind: 'list',
      items: [
        '**The volume already has data**, unless you pass `--replace`.',
        '**A running container mounts the volume.** Stop those containers first.',
      ],
    },
    {
      kind: 'p',
      text:
        'A restore is atomic: the data is swapped in only once the whole archive is in. A restore that fails leaves the volume as it was.',
    },
    { kind: 'h2', text: 'Other machines' },
    {
      kind: 'p',
      text: 'Both commands use the default machine. `--machine NAME` picks another sax machine on macOS.',
    },
  ],
};
