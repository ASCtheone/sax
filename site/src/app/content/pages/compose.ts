import { Page } from '../types';

export const compose: Page = {
  slug: 'compose',
  title: 'Compose projects',
  summary: 'Run compose.yaml projects on the sax engine with sax cmm: every command, its flags, and how it works with docker compose.',
  blocks: [
    {
      kind: 'p',
      text:
        '`sax cmm` runs compose projects on a sax machine. It reads `compose.yaml` the way `docker compose` does: overrides, `.env`, `COMPOSE_*` variables, profiles, `extends` and `include`. The commands and flags are the ones you know, plus a few sax adds: zero-downtime rollouts, a terminal view per project, backups and systemd units.',
    },
    { kind: 'h2', text: 'An example project' },
    {
      kind: 'p',
      text: 'The examples on this page use this web app with a Postgres database:',
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: 'compose.yaml',
      code: `services:
  db:
    image: postgres:17-alpine
    environment:
      POSTGRES_PASSWORD: example
    volumes: [pg:/var/lib/postgresql/data]
    healthcheck: {test: ["CMD", "pg_isready", "-U", "postgres"], interval: 5s, retries: 10}
    restart: unless-stopped
  web:
    build: .
    ports: ["127.0.0.1:8080:8080"]
    depends_on: {db: {condition: service_healthy}}
    restart: unless-stopped
volumes:
  pg: {}`,
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm up -d --build --wait     # build web, start db, wait until healthy
sax cmm ps
sax cmm logs -f web
sax cmm exec db psql -U postgres
sax cmm down`,
    },
    { kind: 'h2', text: 'Global flags' },
    {
      kind: 'p',
      text: 'Project flags come **before** the command, as with `docker compose`:',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `sax cmm [-f FILE]... [-p NAME] [--profile P]... [--env-file F]...
        [--project-directory DIR] [--machine NAME] COMMAND [ARGS]`,
    },
    {
      kind: 'table',
      head: ['Flag', 'Meaning'],
      rows: [
        ['`-f`, `--file FILE`', 'A compose file. Repeat it to add overrides.'],
        ['`-p`, `--project-name NAME`', 'The project name (default: from the directory).'],
        ['`--profile P`', 'Enable a profile. Repeatable.'],
        ['`--env-file F`', 'An env file for variable substitution. Repeatable.'],
        ['`--project-directory DIR`', 'The project directory.'],
        ['`--machine NAME`', 'The sax machine to run on (default `default`; on Linux, the engine on the host).'],
      ],
    },
    {
      kind: 'p',
      text: 'Inside a command, flags may come before or after service names.',
    },
    { kind: 'h2', text: 'up' },
    {
      kind: 'p',
      text: 'Create and start the services, or bring them in line with the compose file.',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `up [-d] [--view|--net] [--build|--no-build] [--wait [--wait-timeout S]] [--force-recreate] [--no-recreate]
   [--remove-orphans] [--pull always|missing|never] [--rollout [--rollout-timeout S] [--min-ready S]] [SERVICE...]`,
    },
    {
      kind: 'table',
      head: ['Flag', 'Meaning'],
      rows: [
        ['`-d`, `--detach`', 'Start in the background. Without it, `up` stays attached and shows the logs.'],
        ['`--build` / `--no-build`', 'Build images before starting / never build.'],
        ['`--wait`', 'Wait until the services are running and healthy. Implies `-d`. `--wait-timeout S` limits the wait.'],
        ['`--force-recreate` / `--no-recreate`', 'Recreate every container / never recreate existing ones.'],
        ['`--remove-orphans`', 'Remove containers of services no longer in the file.'],
        ['`--pull always|missing|never`', 'When to pull images.'],
        ['`--rollout`', 'Update changed services with no downtime. See [Zero-downtime updates](/guide/compose-rollout).'],
        ['`--view` / `--net`', 'Also open a sax session (or a sax net project) for the project. See [View and net for compose](/guide/compose-view).'],
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm up -d
sax cmm up -d --build web          # only web (and what it depends on)
sax cmm up --wait --wait-timeout 60
sax cmm up -d --pull always --remove-orphans`,
    },
    { kind: 'h2', text: 'build' },
    {
      kind: 'code',
      lang: 'text',
      code: 'build [--no-cache] [--pull] [-q] [SERVICE...]',
    },
    {
      kind: 'p',
      text:
        'Build the services that have a `build:` section, on the machine\'s BuildKit. `--no-cache` ignores the cache, `--pull` pulls newer base images, `-q` prints less.',
    },
    { kind: 'h2', text: 'run' },
    {
      kind: 'code',
      lang: 'text',
      code: `run [--rm] [-d] [-T] [--no-deps] [--service-ports] [--name N] [--entrypoint E]
    [-e K=V] [-u USER] [-w DIR] SERVICE [COMMAND [ARGS...]]`,
    },
    {
      kind: 'p',
      text:
        'Run a one-off container of a service, for migrations, scripts or a shell. `--rm` removes it afterwards, `-T` turns off the TTY, `--no-deps` skips starting dependencies, and `--service-ports` publishes the service\'s ports (they are left off by default).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm run --rm web npm run migrate
sax cmm run --rm -e DEBUG=1 --entrypoint sh web`,
    },
    { kind: 'h2', text: 'down' },
    {
      kind: 'code',
      lang: 'text',
      code: 'down [-v] [--remove-orphans]',
    },
    {
      kind: 'p',
      text:
        'Stop and remove the project\'s containers and networks. `-v` (`--volumes`) also removes its volumes. `down` takes no service names, so it can never be mistaken for stopping one service. It also closes the project\'s view and sax net project if `sax cmm` opened them.',
    },
    { kind: 'h2', text: 'ps and logs' },
    {
      kind: 'code',
      lang: 'text',
      code: `ps [-a] [-q] [SERVICE...]
logs [-f] [-t] [-n N] [--no-log-prefix] [SERVICE...]`,
    },
    {
      kind: 'list',
      items: [
        '`ps` lists the containers; `-a` includes stopped ones, `-q` prints only IDs.',
        '`logs` shows the logs; `-f` follows, `-t` adds timestamps, `-n N` (`--tail`) shows the last N lines, `--no-log-prefix` drops the service name prefix.',
      ],
    },
    { kind: 'h2', text: 'exec' },
    {
      kind: 'code',
      lang: 'text',
      code: 'exec [-T] [-d] [-u USER] [-w DIR] [-e K=V] [--index N] SERVICE COMMAND [ARGS...]',
    },
    {
      kind: 'p',
      text:
        'Run a command in a running service container. `-T` turns off the TTY, which you want when piping. `--index N` picks one replica. The command\'s exit code becomes `sax cmm`\'s.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm exec web sh
sax cmm exec -T db pg_dumpall -U postgres | gzip > dump.sql.gz`,
    },
    { kind: 'h2', text: 'restart, stop, start, pull' },
    {
      kind: 'code',
      lang: 'text',
      code: 'restart | stop | start | pull [SERVICE...]',
    },
    {
      kind: 'p',
      text: 'Act on every service, or on the ones you name. `pull` fetches the images without restarting anything.',
    },
    { kind: 'h2', text: 'config' },
    {
      kind: 'code',
      lang: 'text',
      code: 'config [--services]',
    },
    {
      kind: 'p',
      text:
        'Print the project as sax reads it: every file merged, variables substituted. `--services` prints only the service names. Use it to check what an override or env file really changes.',
    },
    { kind: 'h2', text: 'Production commands' },
    {
      kind: 'p',
      text:
        '`sax cmm systemd` writes a systemd unit that brings the project up at boot, and with `--backup` a timer that backs up its volumes. `sax cmm backup` and `sax cmm restore` back up and restore every named volume of the project. See [Run in production](/guide/run-in-production) and [Backups and restore](/guide/backups-restore).',
    },
    { kind: 'h2', text: 'Private registries' },
    {
      kind: 'p',
      text:
        '`sax cm login` saves a registry login, and `sax cmm pull`, `up` and `run` send it whenever they pull from that registry. No docker CLI is needed. sax keeps logins where the docker CLI does: with the credential helper `config.json` names (`credsStore`, `credHelpers`), else in `config.json` itself (`$DOCKER_CONFIG`, or `~/.docker`). A login made with `docker login` works too.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm login registry.example.com             # asks for the user and password
echo "$TOKEN" | sax cm login registry.example.com -u ci --password-stdin
sax cmm up -d                                  # pulls with the saved login
sax cm logout registry.example.com`,
    },
    {
      kind: 'callout',
      tone: 'warn',
      text:
        'Logins belong to the user that runs sax. A project under a system unit (`sax cmm systemd`) runs as root, so log in with `sudo sax cm login`. Without a credential helper the password is stored base64-encoded, not encrypted, in a file only that user can read.',
    },
    { kind: 'h2', text: 'Working with docker compose' },
    {
      kind: 'p',
      text:
        'Containers, networks and volumes carry docker compose\'s labels. Point `docker compose` at the same engine (`DOCKER_HOST`, or [sax cm context](/guide/docker-cli)) and it sees the same projects: `docker compose ps`, `logs` and `down` work on a project `sax cmm` started.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm up -d
sax cm context
docker compose ps        # the same containers`,
    },
  ],
};
