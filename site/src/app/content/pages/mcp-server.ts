import { Page } from '../types';

export const mcpServer: Page = {
  slug: 'mcp-server',
  title: 'MCP server',
  summary: 'Give Claude Code and other agents tools for sessions, virtual networks, containers and compose.',
  blocks: [
    {
      kind: 'p',
      text:
        'sax includes a built-in [Model Context Protocol](https://modelcontextprotocol.io) server. It lets an AI agent start and watch terminal sessions, run apps on virtual networks, and manage containers, sandboxes and compose projects, all as tools. The agent never needs to scrape a terminal: logs come back bounded, and state comes back as JSON.',
    },
    { kind: 'h2', text: 'Start the server' },
    {
      kind: 'p',
      text: '`sax mcp` runs the server over stdio. You normally do not run it by hand: your agent starts it from its config.',
    },
    { kind: 'code', lang: 'bash', code: 'sax mcp' },
    { kind: 'h2', text: 'Configure Claude Code' },
    {
      kind: 'p',
      text: 'Add sax to your Claude Code config, `~/.claude.json`:',
    },
    {
      kind: 'code',
      lang: 'json',
      title: '~/.claude.json',
      code: `{
  "mcpServers": {
    "sax": {
      "command": "sax",
      "args": ["mcp"],
      "type": "stdio"
    }
  }
}`,
    },
    {
      kind: 'callout',
      tone: 'note',
      title: 'Modules',
      text: '`sax mcp` comes with the **term** module. The `sax_cm_*` and `sax_cmm_*` tools work against a sax machine, so they need the container engine. See [Modules](/guide/modules).',
    },
    { kind: 'h2', text: 'Session tools' },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_list_sessions`', 'List all active sessions with status, attached clients, ports, PIDs and creation time.'],
        ['`sax_create_session`', 'Create a new background terminal session. Optional `net` and `ip` put it in a virtual network.'],
        ['`sax_kill_session`', 'Kill a session by name.'],
        ['`sax_kill_all`', 'Kill all running sessions.'],
        ['`sax_tail`', 'Get the last N lines from a session’s active pane (default 10).'],
        ['`sax_send`', 'Send text or keystrokes to a session’s active pane, as typed. `\\n` is Enter; also `\\t`, `\\e` (Escape), `\\xNN` for any byte (`\\x03` is Ctrl-C) and `\\\\` for a backslash.'],
        ['`sax_status`', 'Detailed session status as JSON: tabs, panes, dimensions, clients and ports.'],
        ['`sax_exec`', 'Run a command in a new background session. Optional `net` and `ip` put it in a virtual network.'],
        ['`sax_launch`', 'Launch a GUI or desktop app without a PTY, with process tracking. Reports the existing one if it is already running.'],
      ],
    },
    { kind: 'h3', text: 'The net parameter' },
    {
      kind: 'p',
      text:
        '`sax_exec` and `sax_create_session` take an optional `net`: a vnet router to run the session in, written `<router>` or `<router>:<host>`. The session gets its own virtual IP, so several versions of an app can use the same port. `ip` fixes the virtual IP inside the router and needs `net`. It is the MCP form of `sax -x <name> --net <router>`.',
    },
    { kind: 'h2', text: 'NX and cuc tools' },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_nx_list`', 'List NX workspace projects with serve, dev or start targets, and which are running as sessions.'],
        ['`sax_nx_serve`', 'Start an NX project’s serve target as a background session (`app`).'],
        ['`sax_nx_stop`', 'Stop a running NX session, or all of them if no app is given.'],
        ['`sax_cuc_up`', 'Build and start the cuc dev container (compose, or pull the image). The first build can take minutes.'],
        ['`sax_cuc_claude`', 'Launch Claude Code inside the cuc container as session `cuc-claude`. Needs the container running.'],
        ['`sax_cuc_down`', 'Stop the cuc container and its Claude session.'],
        ['`sax_cuc_status`', 'cuc container and Claude session state as JSON.'],
      ],
    },
    { kind: 'h2', text: 'Virtual network tools' },
    {
      kind: 'p',
      text:
        'The `sax_net_*` tools run the matching `sax net` commands. See [Virtual networks](/guide/vnet-overview) and [Projects in ~/.sax.net](/guide/vnet-projects).',
    },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_net_list`', 'List vnet routers.'],
        ['`sax_net_inspect`', 'Show a router: sessions and their IPs, ordered rules, host URLs and published ports.'],
        ['`sax_net_projects`', 'List the projects `sax_net_up` can start, from `./.sax.lan` and `~/.sax.net`, with their router and whether they are up.'],
        ['`sax_net_up`', 'Start a project: create or update its router, start its apps as tabs of session `<router>`, and the HTTP gateway. Idempotent. Takes `project` or `file`.'],
        ['`sax_net_down`', 'Stop all sessions of a router and release their addresses. Rules are kept.'],
        ['`sax_net_restart`', 'Restart a project’s apps, or one `app`: stop each whole process tree and start it fresh from the env file. Works from any folder.'],
        ['`sax_net_logs`', 'Recent output of a project’s apps, compose style (`api | ...`), `lines` per app (default 100). For live output, use `sax_tail` on `<router>.<app>`.'],
        ['`sax_net_project_add`', 'Add a project to `~/.sax.net` (`name`, optional `dir`, `router`, `domain`).'],
        ['`sax_net_app_add`', 'Add an app to a project: one of `cmd`, `nx` or `npm`, plus `cwd`, `env`, and optionally `port` with a `route` and a `publish` host port.'],
        ['`sax_net_route_add`', 'Add an HTTP route or TCP mapping to a project. First match wins; `at` inserts at a 1-based position.'],
        ['`sax_net_map`', 'Append a rule to a router. HTTP: `bob.lan/api/*` to `api:3200`. TCP: `db.lan:5432` to `db:5432`.'],
      ],
    },
    { kind: 'h2', text: 'Container machine tools' },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_cm_machine_status`', 'State of a sax machine (the Linux VM containers run in; on Linux the host engine) as JSON: state, PID, CPUs, memory, boot time, socket endpoints, shares.'],
        ['`sax_cm_machine_list`', 'List sax machines and their state as JSON.'],
        ['`sax_cm_machine_start`', 'Start a sax machine. Idempotent. `cpus` and `mem` apply on each start, `disk` when the data disk is created.'],
        ['`sax_cm_machine_stop`', 'Stop a sax machine; its containers stop with it.'],
      ],
    },
    { kind: 'h2', text: 'Container tools' },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_cm_run`', 'Run a container (`docker run`): pull the image if missing, create and start it. Detached by default; with `detach` false it waits (bounded) and returns the exit code and last log lines.'],
        ['`sax_cm_create`', 'Create a container without starting it (`docker create`).'],
        ['`sax_cm_ps`', 'List containers as JSON: id, name, image, state, status, ports, compose project and service.'],
        ['`sax_cm_inspect`', 'Inspect a container as JSON: state, exit code, health, command, ports, networks and IPs, mounts, labels.'],
        ['`sax_cm_start`', 'Start a created or stopped container.'],
        ['`sax_cm_stop`', 'Stop a running container (SIGTERM, then SIGKILL after the timeout).'],
        ['`sax_cm_restart`', 'Restart a container.'],
        ['`sax_cm_rm`', 'Remove a container. A running one needs `force`.'],
        ['`sax_cm_logs`', 'The last lines of a container’s output. Bounded, not a stream.'],
        ['`sax_cm_exec`', 'Run a command in a running container (no TTY, no stdin) and return exit code, stdout and stderr (bounded).'],
      ],
    },
    { kind: 'h2', text: 'Image, network and volume tools' },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_cm_image_list`', 'List images as JSON: id, tags, digests, size, created.'],
        ['`sax_cm_image_pull`', 'Pull an image and wait for it; returns its id.'],
        ['`sax_cm_image_rm`', 'Remove an image. One a container uses needs `force`.'],
        ['`sax_cm_image_catalog`', 'What an agent image recipe can pick: languages with default versions, tools, agent CLIs, version-manager styles and bases.'],
        ['`sax_cm_image_dockerfile`', 'The Dockerfile a recipe makes, with its image name, size estimate and the network presets it needs. Checks the recipe without building.'],
        ['`sax_cm_image_build`', 'Build an agent image from a recipe on the machine’s BuildKit, as `sax-agent/NAME`. Takes minutes.'],
        ['`sax_cm_network_list`', 'List networks as JSON.'],
        ['`sax_cm_network_create`', 'Create a network (default driver bridge).'],
        ['`sax_cm_network_rm`', 'Remove a network.'],
        ['`sax_cm_volume_list`', 'List volumes as JSON.'],
        ['`sax_cm_volume_create`', 'Create a named volume.'],
        ['`sax_cm_volume_rm`', 'Remove a volume and its data. One in use is refused unless `force`.'],
      ],
    },
    { kind: 'h2', text: 'Sandbox tools' },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_cm_sandbox_run`', 'Run an agent sandbox: a container whose only way out is an egress proxy that allows just the `allow` rules and `allow_preset` presets (none: no network). The workspace is mounted at the same path. `vm` runs it in its own VM.'],
        ['`sax_cm_sandbox_list`', 'List sandboxes as JSON: name, image, state, workspace.'],
        ['`sax_cm_sandbox_rm`', 'Remove sandboxes by name: the container and its network. Containers sax did not make as sandboxes are refused.'],
        ['`sax_cm_sandbox_logs`', 'A sandbox’s egress decisions as JSON: what it tried to reach and what was allowed or refused.'],
        ['`sax_cm_sandbox_policy`', 'Show or change a running sandbox’s egress allow-list (`add`, `remove`, `set`). Changes apply to new connections at once.'],
      ],
    },
    {
      kind: 'p',
      text: 'See [Sandboxes](/guide/sandboxes) and [Agent images](/guide/agent-images) for what these do.',
    },
    { kind: 'h2', text: 'Compose tools' },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`sax_cmm_up`', 'Create or update a compose project, detached (`sax cmm up -d`). Returns the progress lines and every container’s state and ports.'],
        ['`sax_cmm_down`', 'Stop and remove a project’s containers and networks; volumes too with `volumes`.'],
        ['`sax_cmm_ps`', 'List a project’s containers as JSON: service, number, id, name, state, ports.'],
        ['`sax_cmm_logs`', 'The last lines of a project’s logs, prefixed by container. Not a stream.'],
        ['`sax_cmm_restart`', 'Restart a project’s services.'],
        ['`sax_cmm_stop`', 'Stop a project’s services without removing them.'],
        ['`sax_cmm_start`', 'Start a project’s stopped services.'],
        ['`sax_cmm_pull`', 'Pull a project’s images.'],
        ['`sax_cmm_exec`', 'Run a command in a service’s running container (no TTY) and return exit code, stdout and stderr (bounded).'],
        ['`sax_cmm_config`', 'The resolved compose project: name, directory, services and the YAML (bounded).'],
      ],
    },
    { kind: 'h2', text: 'Cluster tools' },
    {
      kind: 'p',
      text:
        'The `k_*` tools drive a sax k cluster through `sax k` (the k module). Each takes `kubeconfig` and `context`; without them it uses what `sax k` uses: `$KUBECONFIG`, `~/.kube/config`, then this machine\'s admin kubeconfig. Output is bounded, never streamed.',
    },
    {
      kind: 'table',
      head: ['Tool', 'Description'],
      rows: [
        ['`k_get`', 'Objects of a kind (`pods`, `deploy,svc`, `nodes`, ...) by name, or by label and field selector, in a namespace or all of them, as JSON (at most 200; `brief` gives refs and pod phases only).'],
        ['`k_apply`', 'Apply a manifest (YAML or JSON, one or more objects); returns `sax k apply`\'s output.'],
        ['`k_delete`', 'Delete objects of a kind by name or label selector; never a whole kind without one.'],
        ['`k_logs`', 'The last lines of a pod\'s logs (`container`, `previous` for the crashed one). Not a stream.'],
        ['`k_exec`', 'Run a command in a pod\'s container (no TTY) and return exit code, stdout and stderr (bounded, with a timeout).'],
        ['`k_status`', 'Nodes and whether they are Ready, pods by phase, and problems: NotReady nodes, CrashLoopBackOff, OOMKilled, image pull errors, pods Pending too long, failed Jobs.'],
      ],
    },
    { kind: 'h2', text: 'Example agent flows' },
    { kind: 'h3', text: 'Start a dev server and watch it' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax_exec(name="api", command="node server.js")
sax_tail(name="api", lines=20)
sax_send(name="api", text="npm test\\n")
sax_list_sessions()`,
    },
    { kind: 'h3', text: 'Launch a desktop app' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax_launch(name="myapp", command="/path/to/myapp")`,
    },
    { kind: 'h3', text: 'Manage NX services' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax_nx_list()
sax_nx_serve(app="frontend")
sax_nx_stop(app="frontend")`,
    },
    { kind: 'h3', text: 'Bring up a virtual network project' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax_net_project_add(name="dev1", domain="lan")
sax_net_app_add(project="dev1", app="api", cmd="npm run start:dev", cwd="api", port=3200, route="dev1.lan/api/*")
sax_net_up(project="dev1")
sax_net_logs(project="dev1", app="api", lines=50)
sax_net_restart(project="dev1", app="api")`,
    },
    { kind: 'h3', text: 'Run a second version on the same port' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax_exec(name="api-v2", command="npm run dev", net="v2")
sax_tail(name="api-v2", lines=20)`,
    },
    { kind: 'h3', text: 'Build an agent image and run it sandboxed' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax_cm_image_catalog()
sax_cm_image_build(recipe={"name": "web", "base": "debian-13", "versions": "native",
                           "languages": {"node": "lts"}, "tools": ["gh", "ripgrep"],
                           "agents": ["claude-code"]})
sax_cm_sandbox_run(image="sax-agent/web", cmd=["claude"], vm=true, allow_preset=["image"])
sax_cm_sandbox_list()`,
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'Bounded output',
      text: 'Logs and command output from these tools are capped and never streamed, so a chatty process cannot flood the agent’s context. For live output from a session, call `sax_tail` again.',
    },
  ],
};
