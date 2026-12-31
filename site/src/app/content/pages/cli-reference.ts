import { Page } from '../types';

export const cliReference: Page = {
  slug: 'cli-reference',
  title: 'CLI reference',
  summary: 'Every sax command family at a glance, with a link to the page that explains it.',
  blocks: [
    {
      kind: 'p',
      text:
        'A compact list of sax\'s commands, grouped by family. Each command also prints its own help: `sax <command> help`, for example `sax cmm help` or `sax cm sandbox help`. `sax help` lists every command and the module it comes from.',
    },

    { kind: 'h2', text: 'Sessions' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax`', 'Interactive session picker; creates `default` if no session exists.'],
        ['`sax -a <name>`', 'Attach to a session. `<router>.<app>` attaches to one app of a network.'],
        ['`sax -c <name>`', 'Create a session, detached.'],
        ['`sax -ca <name>`', 'Create a session and attach.'],
        ['`sax -x <name> <command...>`', 'Run a command in a new detached session.'],
        ['`sax -xa <name> <command...>`', 'Run a command in a new session and attach.'],
        ['`sax -x <name> --net <router> <command...>`', 'Run a session inside a virtual network.'],
        ['`sax -l`, `sax --list`', 'List active sessions.'],
        ['`sax --kill <name>`', 'Kill a session.'],
        ['`sax --kill-all`', 'Kill all sessions.'],
        ['`sax themes`', 'List the color themes.'],
        ['`sax themes set <name>`', 'Apply a theme preset.'],
        ['`sax completion`, `sax setup`', 'Print a shell completion script; set up shell completion.'],
        ['`sax --version`, `sax -v`', 'Show the version.'],
      ],
    },
    {
      kind: 'p',
      text: 'Details: [Sessions](/guide/sessions), [Keybindings](/guide/keybindings), [Configuration](/guide/configuration).',
    },

    { kind: 'h2', text: 'Scripting' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax --tail <name> [n]`', 'The last N lines of the active pane (default 10).'],
        ['`sax --send <name> <text>`', 'Send text to the active pane; `\\n` is Enter.'],
        ['`sax --status <name>`', 'Session status as JSON.'],
      ],
    },
    { kind: 'p', text: 'Details: [Scripting](/guide/scripting).' },

    { kind: 'h2', text: 'sax net' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax net`', 'List routers.'],
        ['`sax net up [project] [-f file] [-d]`', 'Start a project\'s apps as tabs of session `<router>` and attach (`-d`: stay detached).'],
        ['`sax net down <router|project>`', 'Stop a router\'s apps (or `-f <file>`).'],
        ['`sax net restart [project] [app...] [-f]`', 'Kill apps with their whole process tree and start them fresh; `-f` then follows their logs.'],
        ['`sax net logs [project] [app...] [-f] [-n N|all] [--no-color]`', 'Apps\' output, compose style (default: the last 100 lines per app).'],
        ['`sax net check [project] [-f file]`', 'Validate env files (default: `./.sax.lan`, `~/.sax.net`).'],
        ['`sax net projects`', 'Projects of `./.sax.lan` and `~/.sax.net`, and which are up.'],
        ['`sax net inspect <router>`', 'Sessions, IPs, rules and the URLs to open.'],
        ['`sax net create <router> [--subnet CIDR] [--domain D]`', 'Create a router by hand.'],
        ['`sax net rm <router>`', 'Remove a router.'],
        ['`sax net map <router> <pattern> <target>`', 'Append a rule (first match wins).'],
        ['`sax net unmap <router> <pattern>`', 'Remove a rule.'],
        ['`sax net publish <router> <host-port> <target>`', 'Forward `127.0.0.1:<host-port>` into the router.'],
        ['`sax net unpublish <router> <host-port>`', 'Remove a published port.'],
        ['`sax net gateway [--port N]`', 'Run the HTTP router (normally started for you).'],
        ['`sax net register [domain...]`', 'One sudo prompt: `http://<host>.lan` in browsers (default domain: `lan`).'],
        ['`sax net unregister [domain...]`', 'Undo `register`.'],
      ],
    },
    {
      kind: 'p',
      text: 'Details: [Virtual networks](/guide/vnet-overview), [The gateway](/guide/vnet-gateway).',
    },

    { kind: 'h3', text: 'sax net project' },
    {
      kind: 'p',
      text: 'Edits `~/.sax.net` (or the file the project lives in) from the command line. Comments are kept, and every edit is checked before it is written.',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax net project ls`', 'List projects.'],
        ['`sax net project add <name> [--dir D] [--router R] [--subnet CIDR] [--domain D]`', 'Add a project; `dir` defaults to this folder.'],
        ['`sax net project set <name> [...]`', 'Change a project\'s settings.'],
        ['`sax net project rm <name>`', 'Remove a project.'],
        ['`sax net project show <name>`', 'Apps, routes, ports and URLs.'],
        ['`sax net project app add <project> <app> ...`', 'Add an app: exactly one of `--cmd "..."`, `--nx`, `--npm`, `--cm <service>` or `-- <command...>`; plus `--cwd`, `--ip`, `--env K=V`, `--port N`, `--route PATTERN`, `--publish HOST-PORT`.'],
        ['`sax net project app set <project> <app> ...`', 'Change an app (same flags, plus `--unset-env K`).'],
        ['`sax net project app rm <project> <app>`', 'Remove an app with its routes and ports.'],
        ['`sax net project route add <project> <pattern> <app:port> [--at N]`', 'Add a route, optionally at a position.'],
        ['`sax net project route rm <project> <pattern>`', 'Remove a route.'],
        ['`sax net project port add <project> <host-port> <app:port>`', 'Publish a port on `127.0.0.1`.'],
        ['`sax net project port rm <project> <host-port>`', 'Remove a published port.'],
      ],
    },
    { kind: 'p', text: 'Details: [Projects](/guide/vnet-projects).' },

    { kind: 'h2', text: 'sax nx and sax cuc' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax nx`', 'List NX projects with serve targets (`serve`, `dev` or `start`).'],
        ['`sax nx serve [app]`', 'Serve an app as a detached session (a picker without app).'],
        ['`sax nx <app>`', 'Short for `sax nx serve <app>`.'],
        ['`sax nx stop [app]`', 'Stop an app (all NX sessions without app).'],
        ['`sax cuc up`', 'Build and start the cuc dev container with compose, or pull `ghcr.io/asctheone/cuc`.'],
        ['`sax cuc claude`', 'Launch or attach Claude inside the container (session `cuc-claude`).'],
        ['`sax cuc status`', 'Container and session state as JSON.'],
        ['`sax cuc down`', 'Stop the session and the container.'],
      ],
    },
    { kind: 'p', text: 'Details: [NX and cuc](/guide/nx-and-cuc).' },

    { kind: 'h2', text: 'sax mcp' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [['`sax mcp`', 'Start the MCP server on stdio, for Claude Code and other agents.']],
    },
    { kind: 'p', text: 'Details: [MCP server](/guide/mcp-server).' },

    { kind: 'h2', text: 'sax cm' },
    { kind: 'h3', text: 'Builds and contexts' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm build [--machine name] [docker build flags] PATH`', 'Build a Dockerfile on the machine\'s BuildKit.'],
        ['`sax cm run [-d] [--rm] [-it] [-p ...] [-e ...] [-v ...] IMAGE [CMD...]`', 'Run one container from an image, as `docker run` does. See [Run and manage containers](/guide/container-engine#run-and-manage-containers).'],
        ['`sax cm ps` / `logs` / `exec` / `stop` / `start` / `restart` / `kill` / `rm` / `inspect`', 'Manage containers, with docker\'s flags.'],
        ['`sax cm images` / `pull` / `rmi`', 'Manage images.'],
        ['`sax cm context [name]`', 'Make the docker CLI use a machine (context `sax`, or `sax-<name>`).'],
        ['`sax cm context ls`', 'Docker contexts, the current one marked.'],
        ['`sax cm context rm [name]`', 'Remove a machine\'s context.'],
        ['`sax cm context default`', 'Switch the docker CLI back to its default context.'],
        ['`sax cm context link [name] [--force]`', 'Link `/var/run/docker.sock` to the machine (sudo), for tools that ignore contexts.'],
        ['`sax cm login [REGISTRY] [-u USER] [--password-stdin]`', 'Check a registry login through the engine and save it for `sax cmm` pulls (Docker Hub by default).'],
        ['`sax cm logout [REGISTRY]`', 'Forget a registry login.'],
      ],
    },
    { kind: 'h3', text: 'Machines' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm machine start [name] [--cpus N] [--mem MiB] [--disk GiB] [--no-home]`', 'Boot a container machine (a Linux VM on macOS). `--disk` applies when the data disk is created.'],
        ['`sax cm machine stop [name]`', 'Stop it.'],
        ['`sax cm machine status [name] [--json]`', 'Its state and sockets. On Linux: whether the engine and BuildKit run.'],
        ['`sax cm machine ls`', 'List machines.'],
        ['`sax cm machine ssh [name] [-- cmd args...]`', 'A shell, or a command, in the machine.'],
        ['`sax cm machine df [name]`', 'Data disk usage.'],
        ['`sax cm machine rm [name] [-f]`', 'Delete it and its data disk (`-f`: stop first).'],
      ],
    },
    { kind: 'h3', text: 'Sandboxes' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm sandbox run [flags] IMAGE [COMMAND [ARG...]]`', 'Run an agent in a container whose only way out is an egress allow-list. Flags include `--allow RULE`, `--allow-preset P`, `--cred CRED`, `--workspace DIR`, `--vm`, `-d`, `--rm`.'],
        ['`sax cm sandbox ls`', 'List sandboxes.'],
        ['`sax cm sandbox logs [-f] [--tail N] NAME`', 'The proxy\'s decisions: allow, credential, deny, error.'],
        ['`sax cm sandbox policy [--add RULE]... [--remove RULE]... | [--set RULE,...] NAME`', 'Print or change the allow-list while the sandbox runs.'],
        ['`sax cm sandbox rm NAME...`', 'Remove sandboxes.'],
      ],
    },
    { kind: 'h3', text: 'Agent images' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm image new`', 'Ask what you want, save the recipe (`sax-image.yaml`) and build it.'],
        ['`sax cm image build [-f FILE] [-t TAG] [--refresh] [--platform P,...] [--push]`', 'Build a recipe as `sax-agent/NAME`.'],
        ['`sax cm image dockerfile [-f FILE]`', 'Print the Dockerfile a recipe makes.'],
        ['`sax cm image catalog`', 'What a recipe can pick, and the version-manager styles.'],
      ],
    },
    { kind: 'h3', text: 'Monitor and volumes' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax cm monitor [flags]`', 'Watch the engine: alert webhooks, serve `/health` and `/metrics`.'],
        ['`sax cm monitor test [flags]`', 'Send a test alert (exit 1 if a webhook fails).'],
        ['`sax cm monitor unit-failed [flags] UNIT`', 'Alert that a systemd unit failed (what `sax-alert@.service` runs).'],
        ['`sax cm volume backup VOLUME [-o FILE|-] [--no-pause]`', 'A volume\'s files as a tar.gz.'],
        ['`sax cm volume restore VOLUME FILE|- [--replace]`', 'Fill a volume from a backup.'],
      ],
    },
    {
      kind: 'p',
      text:
        'Most `sax cm` commands take `--machine NAME` (default `default`). Details: [The container engine](/guide/container-engine), [The docker CLI](/guide/docker-cli), [Sandboxes](/guide/sandboxes), [Agent images](/guide/agent-images), [Monitoring](/guide/monitoring), [Volumes](/guide/volumes).',
    },

    { kind: 'h2', text: 'sax cmm' },
    {
      kind: 'p',
      text:
        'Compose on the engine. Global flags go before the command: `-f FILE`, `-p NAME`, `--profile P`, `--env-file F`, `--project-directory DIR`, `--machine NAME`.',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`up [-d] [--wait] [--build] [--pull ...] [SERVICE...]`', 'Create and start the project. `--wait` implies `-d`.'],
        ['`up --rollout [--rollout-timeout S] [--min-ready S]`', 'Update changed services with no downtime.'],
        ['`up --view` / `up --net`', 'Bring it up and open a sax session (or a sax net project) for it.'],
        ['`view [-a|-d]`', 'A sax session with one tab per service: its URLs, then its logs.'],
        ['`net [-a|-d]`', 'The project as a sax net project: `http://<svc>.<project>.localhost:7480`.'],
        ['`down [-v] [--remove-orphans]`', 'Stop and remove containers (`-v`: volumes too).'],
        ['`ps [-a] [-q] [SERVICE...]`', 'Services, state and health.'],
        ['`logs [-f] [-t] [-n N] [--no-log-prefix] [SERVICE...]`', 'Service logs.'],
        ['`exec [-T] [-d] [-u USER] [-w DIR] [-e K=V] SERVICE COMMAND...`', 'Run a command in a running service.'],
        ['`run [--rm] [-d] ... SERVICE [COMMAND...]`', 'Run a one-off container.'],
        ['`build [--no-cache] [--pull] [-q] [SERVICE...]`', 'Build services.'],
        ['`restart`, `stop`, `start`, `pull [SERVICE...]`', 'The usual lifecycle commands.'],
        ['`config [--services]`', 'The resolved project, or just its service names.'],
        ['`systemd [--user] [-o DIR] [--backup SCHEDULE [--backup-dir DIR] [--keep N]]`', 'A systemd unit that brings the project up at boot, plus an optional backup service and timer.'],
        ['`backup [-o DIR] [--keep N] [--no-pause]`', 'Every named volume to `DIR/<project>/<volume>-<UTC time>.tar.gz`.'],
        ['`restore [--replace] VOLUME FILE`', 'Fill a volume from a backup.'],
        ['`up --k [--remove-orphans] [SERVICE...]`', 'Convert the project and apply it to a sax k cluster. Every `--k` command takes `--kubeconfig FILE`, `--context NAME`, `-n NAMESPACE`.'],
        ['`down --k [-v]`, `ps --k [-q]`, `config --k`', 'Delete the project from the cluster (`-v`: its claims too), list its pods, print the objects.'],
        ['`view --k [--exec]`', 'A sax session with a tab per pod of the project, following its logs (`--exec`: a shell).'],
      ],
    },
    {
      kind: 'p',
      text: 'Details: [Compose](/guide/compose), [Rollouts](/guide/compose-rollout), [Compose view](/guide/compose-view), [Compose on a sax k cluster](/guide/compose-cluster), [Backups and restore](/guide/backups-restore).',
    },

    { kind: 'h2', text: 'sax kview' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax kview [-n NS | -A] [-l SELECTOR] [--kubeconfig F] [--context C] [--name S] [-a|-d]`', 'A sax session with one tab per pod of a sax k cluster, each following the pod\'s logs.'],
        ['`sax kview ... --exec [-c CONTAINER] [--shell SH]`', 'The same with a shell in each running pod.'],
      ],
    },
    {
      kind: 'p',
      text: 'Details: [Compose on a sax k cluster](/guide/compose-cluster#a-tab-per-pod).',
    },

    { kind: 'h2', text: 'sax k dashboard' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax k dashboard [--listen 127.0.0.1:PORT] [--kubeconfig F] [--context C]`', 'A web dashboard of the cluster, at the URL with a token it prints. It acts with the kubeconfig\'s rights.'],
      ],
    },
    {
      kind: 'p',
      text: 'Details: [The sax k dashboard](/guide/cluster-dashboard).',
    },

    { kind: 'h2', text: 'sax vm' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax vm status`', 'Where the saxvm runtime is. On Linux it checks the shim and runtime files.'],
        ['`sax vm version`', 'The vm module\'s version.'],
      ],
    },
    { kind: 'p', text: 'Details: [saxvm](/guide/saxvm).' },

    { kind: 'h2', text: 'Modules and updates' },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax plugin`, `sxp`', 'Each module: installed version and latest release.'],
        ['`sax plugin install NAME...`, `sxp -i NAME...`', 'Install or update modules.'],
        ['`sxp -i`', 'Update sax and every installed module.'],
        ['`sax update`', 'Update sax and its modules to the latest release (disabled for Homebrew installs).'],
        ['`sax help`', 'Every command, grouped by module.'],
      ],
    },
    { kind: 'p', text: 'Details: [Modules](/guide/modules), [Installation](/guide/installation).' },

    { kind: 'h2', text: 'Short names and short forms' },
    {
      kind: 'table',
      head: ['Command', 'Short name', 'Short forms'],
      rows: [
        ['`sax plugin`', '`sxp`', '`ls` (list), `i` (install, also `-i`)'],
        ['`sax cm`', '`sxcm`', '`b` (build), `ctx` (context), `sb` (sandbox), `m` (machine), `img` (image), `vol` (volume)'],
        ['`sax cm machine`', '`sxcm m`', '`up` (start), `down` (stop), `st` (status), `sh` (ssh)'],
        ['`sax vm`', '`sxvm`', '`st` (status), `v` (version)'],
      ],
    },
    {
      kind: 'p',
      text: '`sxcm m st` is `sax cm machine status`; `sxp i cm` is `sax plugin install cm`.',
    },
  ],
};
