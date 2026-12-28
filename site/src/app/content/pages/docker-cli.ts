import { Page } from '../types';

export const dockerCli: Page = {
  slug: 'docker-cli',
  title: 'Docker CLI, contexts and builds',
  summary: 'Point the docker CLI and docker compose at the sax engine, and build images on its BuildKit.',
  blocks: [
    {
      kind: 'p',
      text:
        'The sax engine serves the Docker API, so you keep using the `docker` CLI, `docker compose` and the tools built on them. You only have to tell them where the engine is. sax does that with a docker context, and builds images on the machine\'s BuildKit with or without the Docker CLI.',
    },
    { kind: 'h2', text: 'Docker contexts' },
    {
      kind: 'p',
      text:
        '`sax cm context` writes a docker context for a machine and makes it the current one. After that, every `docker` command goes to the sax engine. The rest of your docker `config.json` is kept.',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm context [name]`', 'Make the docker CLI use machine `name` (default `default`).'],
        ['`sax cm context ls`', 'List docker contexts, with the current one marked `*`.'],
        ['`sax cm context rm [name]`', 'Remove machine `name`\'s context.'],
        ['`sax cm context default`', 'Switch the docker CLI back to its own default context.'],
        ['`sax cm context link [name] [--force]`', 'Link `/var/run/docker.sock` to the machine\'s socket (uses sudo), for tools that ignore contexts. `--force` replaces a link that points elsewhere.'],
      ],
    },
    {
      kind: 'p',
      text:
        'The context is called `sax` for the default machine and `sax-<name>` for others. It is written to the docker CLI\'s config directory: `$DOCKER_CONFIG`, or `~/.docker`. On Linux the default machine\'s context points at the engine on the host (`/run/sax/engine.sock`).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm context              # docker now uses context sax
docker ps
sax cm context ls
sax cm context default      # back to Docker's own engine`,
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'link refuses to clobber',
      text: '`sax cm context link` leaves `/var/run/docker.sock` alone when it is a real socket rather than a link (another engine is probably using it), and refuses to replace a link to somewhere else unless you pass `--force`.',
    },
    { kind: 'h2', text: 'DOCKER_HOST wins' },
    {
      kind: 'p',
      text:
        'When `DOCKER_HOST` is set, the docker CLI uses it and ignores every context. `sax cm context` warns you when that is the case. You can also skip contexts and set `DOCKER_HOST` yourself, for one command or a whole shell:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `# macOS: the machine's socket
export DOCKER_HOST=unix://$HOME/.sax/machines/default/docker.sock
# Linux: the engine on this host
export DOCKER_HOST=unix:///run/sax/engine.sock
# Linux, rootless engine
export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/sax/engine.sock`,
    },
    {
      kind: 'p',
      text:
        'The order is: `DOCKER_HOST` if set, then the current context, then (for tools that ignore both) `/var/run/docker.sock`, which `sax cm context link` can point at sax.',
    },
    { kind: 'h2', text: 'Using docker and docker compose' },
    {
      kind: 'p',
      text:
        'With the context set, use the Docker CLI as usual: run, ps, logs, exec, volumes, networks, images. `docker compose` works too, including attached `up`, `depends_on` with `condition: service_healthy`, and `docker compose build`.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `docker run -d --name web -p 127.0.0.1:8080:80 nginx:alpine
curl -s localhost:8080 | head -3
docker compose up -d
docker compose ps`,
    },
    {
      kind: 'p',
      text:
        'sax has its own compose runner, `sax cmm`, with extras such as zero-downtime rollouts, backups and systemd units. See [Compose projects](/guide/compose).',
    },
    { kind: 'h2', text: 'Builds' },
    { kind: 'h3', text: 'sax cm build' },
    {
      kind: 'p',
      text:
        '`sax cm build` builds a Dockerfile on the machine\'s BuildKit and stores the image where the engine sees it. It needs no Docker CLI. It takes `docker build`\'s flags; `--machine name` picks another machine.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm build -t app:dev .
sax cm build --machine build -f Dockerfile.prod --build-arg VERSION=1.2 --target runtime -t app:1.2 .
sax cm build --platform linux/amd64,linux/arm64 --push -t registry.example.com/app:1.2 .`,
    },
    {
      kind: 'table',
      head: ['Flag', 'Meaning'],
      rows: [
        ['`-t`, `--tag`', 'The image name.'],
        ['`-f`, `--file`', 'The Dockerfile.'],
        ['`--build-arg K=V`', 'A build argument; `K` alone takes the value from your environment.'],
        ['`--label K=V`', 'An image label.'],
        ['`--target`', 'The stage to build.'],
        ['`--platform`', 'One or more platforms.'],
        ['`--no-cache`, `--pull`', 'Build without the cache; pull newer base images.'],
        ['`--push`, `--sbom`', 'Push to the registry in `-t`; attach an SBOM.'],
        ['`-q`, `--iidfile`, `--progress`', 'Print only the image ID; write it to a file; choose the progress output.'],
      ],
    },
    {
      kind: 'p',
      text:
        '`sax cm build` does not take `--secret`, `--ssh`, `--cache-from`, `--cache-to`, `--output`, `--build-context`, `--network`, `--add-host` and a few others yet. For those, use `docker build` against the engine. The first Ctrl-C cancels the build; a second one kills it.',
    },
    { kind: 'h3', text: 'docker build and buildx' },
    {
      kind: 'p',
      text:
        'The engine also serves Docker\'s builder endpoints from the same BuildKit, so `docker build`, `docker buildx build` and `docker compose build` work against the sax context, with secrets, SSH forwarding, `--push` and multi-platform builds.',
    },
    { kind: 'h2', text: 'Compose labels' },
    {
      kind: 'p',
      text:
        '`sax cmm` writes docker compose\'s own labels on the containers, networks and volumes it creates (project, service, number, config hash and so on). So `docker compose ls`, `ps` and `down` see projects that `sax cmm` started, as long as the docker CLI talks to the same engine (`DOCKER_HOST` or `sax cm context`).',
    },
  ],
};
