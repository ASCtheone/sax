import { Page } from '../types';

export const sandboxes: Page = {
  slug: 'sandboxes',
  title: 'Agent sandboxes',
  summary: 'Run an agent in a container whose only way out is an egress allow-list, with your project at the same path and secrets it never sees.',
  blocks: [
    {
      kind: 'p',
      text:
        'Letting an agent run commands on your machine is risky: it can read anything, reach anything, and leak what it finds. `sax cm sandbox` runs it in a container instead. The container sees your project and nothing else of your disk, and it can reach only the hosts you allow. API keys can be added to its requests without ever entering the container.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd ~/src/shop
sax cm sandbox run --allow-preset anthropic,npm,github node:22 bash`,
    },
    { kind: 'h2', text: 'What a sandbox is' },
    {
      kind: 'list',
      items: [
        '**Egress through a proxy only.** The sandbox runs on its own internal network, walled off from the host. `HTTP_PROXY` and `HTTPS_PROXY` point at an egress proxy, which the engine serves on the network\'s gateway. The proxy allows just the listed hosts, **none by default**.',
        '**No private addresses.** Private and loopback addresses stay blocked unless an address rule lists them.',
        '**Reduced privileges.** No raw sockets, and `no-new-privileges`.',
        '**Your workspace at the same path.** The workspace (default: the current directory) is mounted at the same path and is the working directory, so paths in errors and logs match your editor.',
      ],
    },
    { kind: 'h2', text: 'Commands' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax cm sandbox run [--machine M] [--name N] [--allow RULE]... [--allow-preset P,...] [--cred CRED]...
                   [--workspace DIR | --no-workspace] [--unsafe-workspace] [--vm]
                   [-e K=V]... [-u USER] [-d | --rm] IMAGE [COMMAND [ARG...]]
sax cm sandbox ls [--machine M]
sax cm sandbox logs [--machine M] [-f] [--tail N] NAME
sax cm sandbox policy [--machine M] [--add RULE]... [--remove RULE]... | [--set RULE,...] NAME
sax cm sandbox rm [--machine M] NAME...`,
    },
    { kind: 'h3', text: 'run' },
    {
      kind: 'table',
      head: ['Flag', 'Meaning'],
      rows: [
        ['`--name N`', 'The sandbox\'s name. Default `sandbox-<workspace directory>`.'],
        ['`--allow RULE`', 'Allow a host, domain or address. Repeatable. See the rule syntax below.'],
        ['`--allow-preset P,...`', 'Allow a tool\'s hosts. `--allow-preset P` is the same as `--allow @P`.'],
        ['`--cred CRED`', 'Add a secret to requests for a host, without giving it to the sandbox. Repeatable.'],
        ['`--workspace DIR`', 'Mount `DIR` instead of the current directory.'],
        ['`--no-workspace`', 'Mount nothing.'],
        ['`--unsafe-workspace`', 'Allow a workspace the safety checks refuse.'],
        ['`--vm`', 'Run the sandbox in its own micro-VM (`--isolation vm`), where the engine has saxvm.'],
        ['`-e K=V`, `-u USER`', 'An environment variable (repeatable); the user to run as.'],
        ['`-d` / `--rm`', 'Run in the background / remove the sandbox when it exits. They do not go together.'],
        ['`--machine M`', 'The sax machine to use.'],
      ],
    },
    {
      kind: 'p',
      text: 'In a terminal, `run` attaches with a TTY sized to your window. With `-d` it returns at once; remove the sandbox later with `sax cm sandbox rm`.',
    },
    { kind: 'h3', text: 'ls, logs and rm' },
    {
      kind: 'list',
      items: [
        '`ls` lists sandboxes with their image, status and workspace.',
        '`logs NAME` prints the proxy\'s decisions for the sandbox, `-f` follows new ones, `--tail N` (`-n`) shows the last N (0, the default, is all).',
        '`rm NAME...` removes sandboxes.',
      ],
    },
    { kind: 'h2', text: 'Allow rules' },
    {
      kind: 'p',
      text: 'A RULE is one of these, each with an optional `:port`:',
    },
    {
      kind: 'table',
      head: ['Rule', 'Allows'],
      rows: [
        ['`example.com`', 'That host.'],
        ['`*.example.com`', 'Its subdomains.'],
        ['`10.0.0.0/8` or `10.1.2.3`', 'An address range or one address. This is how you open a private or loopback address.'],
        ['`*`', 'Every public host.'],
        ['`@PRESET`', 'The hosts of a tool, from the preset list.'],
        ['`api.example.com:8443`', 'A host on one port only.'],
      ],
    },
    {
      kind: 'p',
      text:
        '**Presets:** `alpine`, `anthropic`, `copilot`, `crates`, `debian`, `deno`, `github`, `gitlab`, `go`, `google`, `maven`, `npm`, `nuget`, `openai`, `packagist`, `pypi`, `rubygems`, `ubuntu`.',
    },
    {
      kind: 'p',
      text:
        'The special preset **`image`** is the list of presets an agent image\'s label names. `sax cm image build` sets that label, and sax reads it when the sandbox starts. See [Agent images](/guide/agent-images).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm sandbox run --allow-preset anthropic,npm,github node:22 bash
sax cm sandbox run --allow api.example.com --allow '*.cdn.example.com:443' python:3.13 bash
sax cm sandbox run --allow 10.0.5.20:5432 --allow-preset pypi python:3.13 bash   # a private database
sax cm sandbox run --vm --allow-preset image ghcr.io/asctheone/sax-agent:full claude`,
    },
    { kind: 'h2', text: 'The workspace' },
    {
      kind: 'p',
      text:
        'Hand the agent a project directory, not your whole disk. Without `--unsafe-workspace`, sax refuses these as a workspace:',
    },
    {
      kind: 'list',
      items: [
        'The root directory `/`.',
        'Your home directory.',
        'Any directory that contains, or lies inside, a directory holding the engine\'s sockets or machine state: `~/.sax`, and on Linux the engine\'s socket directories (`/run/sax`). Those sockets would let the sandbox drive the engine.',
      ],
    },
    {
      kind: 'p',
      text:
        'On macOS the machine shares only your home directory, so the workspace must be inside it. Use `--workspace` to pick another directory, or `--no-workspace` for none.',
    },
    { kind: 'h2', text: 'Credentials without exposure' },
    {
      kind: 'p',
      text:
        'An agent needs an API key, but a key inside the sandbox can be read and sent anywhere. With `--cred`, the key stays outside: the proxy adds it to requests on their way out.',
    },
    {
      kind: 'code',
      lang: 'text',
      code: `HOST[:PORT]=env:NAME
HOST[:PORT]=file:PATH
... then optionally ,header=NAME and ,scheme=WORD`,
    },
    {
      kind: 'list',
      items: [
        '`env:NAME` reads the secret from an environment variable here; `file:PATH` reads it from a file.',
        'By default the proxy sends `Authorization: Bearer <secret>`. `scheme=WORD` replaces `Bearer`. `header=NAME` uses another header, which gets the secret alone.',
        'The port is 443 unless given. The credential\'s host is allowed too, so you need no separate `--allow` for it.',
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm sandbox run \\
  --cred api.anthropic.com=env:ANTHROPIC_API_KEY,header=x-api-key \\
  --cred api.github.com=file:$HOME/.config/gh-token,scheme=token \\
  --allow-preset npm node:22 bash`,
    },
    { kind: 'h3', text: 'How it works' },
    {
      kind: 'steps',
      items: [
        { title: 'The secret is read on your side', text: 'sax reads it from the variable or file and gives it to the engine, never to the sandbox.' },
        { title: 'The sandbox trusts its own CA', text: 'Each sandbox gets its own certificate authority. The sandbox trusts it through `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS` and similar variables.' },
        { title: 'The proxy ends TLS for that host', text: 'For HTTPS to the credential\'s host, the proxy terminates TLS with the sandbox\'s CA, adds the header, and sends the request on to the real host.' },
        { title: 'Everything else stays end-to-end', text: 'Other hosts are tunnelled with end-to-end TLS; the proxy never sees inside.' },
      ],
    },
    { kind: 'h2', text: 'Proxy decision logs' },
    {
      kind: 'p',
      text:
        'The engine keeps a log of what the proxy decided for each connection: `allow`, `credential` (allowed, with a secret added), `deny` or `error`. Read it to see what an agent tried to reach, and to find a host you forgot to allow.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm sandbox logs sandbox-shop
sax cm sandbox logs -f --tail 20 sandbox-shop`,
    },
    { kind: 'h2', text: 'Change the policy while it runs' },
    {
      kind: 'p',
      text:
        '`sax cm sandbox policy NAME` prints the allow-list. With `--add`, `--remove` or `--set`, it changes it while the sandbox runs, and **new connections follow it at once**. No restart needed.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm sandbox policy sandbox-shop                      # show
sax cm sandbox policy --add @pypi sandbox-shop         # open PyPI
sax cm sandbox policy --remove '*' sandbox-shop
sax cm sandbox policy --set api.example.com,@npm sandbox-shop   # replace the list`,
    },
    {
      kind: 'list',
      items: [
        '`--set` replaces the whole list, so it cannot be combined with `--add` or `--remove`.',
        'A host with a credential stays allowed even if you remove its rule; sax says so.',
        'An empty list prints `(no rules: everything is denied)`.',
      ],
    },
    {
      kind: 'callout',
      tone: 'tip',
      title: 'Stronger isolation',
      text: 'A sandbox shares the kernel with other containers. For code you trust even less, add `--vm` to run it in its own micro-VM. See [Micro-VMs (saxvm)](/guide/saxvm).',
    },
  ],
};
