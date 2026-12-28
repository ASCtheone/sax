import { Page } from '../types';

export const agentImages: Page = {
  slug: 'agent-images',
  title: 'Agent images',
  summary: 'Build development environments for agents from a short recipe: a base, version managers, languages, tools and agent CLIs.',
  blocks: [
    {
      kind: 'p',
      text:
        'An agent in a sandbox needs the same tools you have: a language runtime, git, a package manager, its own CLI. `sax cm image` builds such an **agent image** from a short recipe, `sax-image.yaml`. The result is an ordinary OCI image, made to run as a micro-VM sandbox.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm image new                                   # answer a few questions, get a recipe and an image
sax cm sandbox run --vm --allow-preset image sax-agent/web claude`,
    },
    { kind: 'h2', text: 'Commands' },
    {
      kind: 'code',
      lang: 'text',
      code: `sax cm image new [--from FILE] [-o FILE] [--force] [-t TAG] [--machine M]
sax cm image build [-f sax-image.yaml] [-t TAG] [--refresh] [--machine M]
                   [--platform P,...] [--push]
sax cm image dockerfile [-f sax-image.yaml]
sax cm image catalog`,
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`new`', 'The builder. Asks for a name, a base, the version managers, the languages and their versions, tools and agent CLIs, then saves the recipe and builds it.'],
        ['`build`', 'Builds the recipe (default `./sax-image.yaml`) on the machine\'s BuildKit, tagged `sax-agent/NAME`.'],
        ['`dockerfile`', 'Prints the Dockerfile the recipe makes, without building.'],
        ['`catalog`', 'Lists what a recipe can pick, with default versions and sizes, and the version-manager styles.'],
      ],
    },
    { kind: 'h3', text: 'new' },
    {
      kind: 'list',
      items: [
        '`--from FILE`: start from this recipe, and save it there.',
        '`-o FILE`: where to save the recipe (default `sax-image.yaml`, or `--from`\'s file).',
        '`--force`: overwrite the recipe file.',
        '`-t TAG`, `--machine M`: the tag and machine for the build.',
      ],
    },
    { kind: 'h3', text: 'build' },
    {
      kind: 'list',
      items: [
        '`-f FILE`: the recipe. `-t TAG`: another tag than `sax-agent/NAME`.',
        '`--refresh`: build without the cache and pull the base again, for updated packages and the newest versions.',
        '`--platform linux/amd64,linux/arm64`: build for other platforms too. The machine keeps its own.',
        '`--push`: send the image to the registry named in `-t`, with an **SBOM** and **provenance**. `--push` needs `-t REGISTRY/NAME:TAG`.',
      ],
    },
    { kind: 'h2', text: 'The recipe' },
    {
      kind: 'code',
      lang: 'yaml',
      title: 'sax-image.yaml',
      code: `name: web
versions: native        # native (nvm, uv, rustup), mise, native-pyenv
languages: {node: lts, typescript: latest, python: "3.13"}
tools: [gh, ripgrep]
agents: [claude-code, codex]`,
    },
    {
      kind: 'table',
      head: ['Field', 'Meaning'],
      rows: [
        ['`name`', 'The image\'s name: it is tagged `sax-agent/<name>`.'],
        ['`base`', 'The distribution: `debian-13` (default) or `ubuntu-24.04`.'],
        ['`versions`', 'The version-manager style (default `native`).'],
        ['`languages`', 'A map of language to version: `lts`, `latest`, or a version such as `22`, `3.13` or `1.25.4`. An empty version means the language\'s default.'],
        ['`tools`', 'A list of tools.'],
        ['`agents`', 'A list of agent CLIs.'],
        ['`sudo`', '`true` gives the image\'s `agent` user passwordless sudo.'],
      ],
    },
    {
      kind: 'p',
      text: 'Unknown fields are errors, so a typo never silently drops a choice.',
    },
    { kind: 'h3', text: 'Version-manager styles' },
    {
      kind: 'table',
      head: ['`versions:`', 'How languages are installed'],
      rows: [
        ['`native`', 'Each language\'s own manager: nvm (Node), uv (Python), rustup (Rust), Go\'s tarball.'],
        ['`mise`', 'mise for every language.'],
        ['`native-pyenv`', 'Like `native`, with pyenv for Python.'],
      ],
    },
    { kind: 'h3', text: 'What you can pick' },
    {
      kind: 'list',
      items: [
        '**Languages:** `node`, `typescript`, `python`, `go`, `rust`, `java`, `ruby`, `bun`, `deno`, `php`, `dotnet`, `zig`.',
        '**Tools:** `gh`, `ripgrep`, `fd`, `make`, `cmake`, `build-essential`, `clang`, `sqlite3`, `zsh`, `tmux`, `vim`, `nano`, `playwright` (with Chromium).',
        '**Agents:** `claude-code`, `codex`, `gemini`, `copilot`.',
      ],
    },
    {
      kind: 'p',
      text: '`sax cm image catalog` prints the current list with each item\'s default version and approximate size.',
    },
    { kind: 'h2', text: 'Every component is checked' },
    {
      kind: 'p',
      text:
        'Every build ends by running each component\'s check (for example `claude --version` or `rg --version`). The image is tagged only when everything in it works, so a broken install fails the build instead of the agent.',
    },
    { kind: 'h2', text: 'Run it as a sandbox' },
    {
      kind: 'p',
      text:
        'The build sets a label listing the network presets the image\'s tools need: npm for Node agents, PyPI, the agents\' APIs. `--allow-preset image` reads that label when the sandbox starts, so the sandbox can reach exactly those hosts. The build prints the command to run it.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm image build
# ends with: built sax-agent/web (needs <presets>): sax cm sandbox run --vm --allow-preset image sax-agent/web
sax cm sandbox run --vm --allow-preset image sax-agent/web claude`,
    },
    {
      kind: 'p',
      text: 'See [Agent sandboxes](/guide/sandboxes) for credentials, the workspace and live policy changes.',
    },
    { kind: 'h2', text: 'Prebuilt images' },
    {
      kind: 'p',
      text:
        'Ready-made images are rebuilt every week with updated packages, for amd64 and arm64. `sax cm sandbox run` pulls them.',
    },
    {
      kind: 'table',
      head: ['Tag', 'Contents'],
      rows: [
        ['`ghcr.io/asctheone/sax-agent:base`', 'Debian 13 with the tools every image has (git, curl, jq, ...), gh, ripgrep and fd. No language, no agent CLI.'],
        ['`ghcr.io/asctheone/sax-agent:node`', 'base, with Node LTS (nvm) and TypeScript.'],
        ['`ghcr.io/asctheone/sax-agent:python`', 'base, with Python 3.13 (uv).'],
        ['`ghcr.io/asctheone/sax-agent:full`', 'Node, TypeScript, Python, Go and Rust with native version managers; gh, ripgrep, fd, make, build-essential; Claude Code, Codex, Gemini and Copilot.'],
        ['`ghcr.io/asctheone/sax-agent:full-mise`', 'The same as `full`, with mise managing every language.'],
        ['`ghcr.io/asctheone/sax-agent:full-pyenv`', 'The same as `full`, with pyenv for Python.'],
      ],
    },
    {
      kind: 'p',
      text: 'Each tag also exists dated, such as `full-2026-12-21`, when you need a fixed version.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: 'sax cm sandbox run --vm --allow-preset image ghcr.io/asctheone/sax-agent:full claude',
    },
    { kind: 'h2', text: 'Publish your own' },
    {
      kind: 'p',
      text: 'Build for both architectures and push, with an SBOM and provenance attached:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: 'sax cm image build --platform linux/amd64,linux/arm64 --push -t registry.example.com/agents/web:1',
    },
    { kind: 'h2', text: 'For agents: MCP tools' },
    {
      kind: 'p',
      text:
        'Agents can do the same through the [MCP server](/guide/mcp-server): `sax_cm_image_catalog`, `sax_cm_image_dockerfile` and `sax_cm_image_build`.',
    },
  ],
};
