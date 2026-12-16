# Agent images: a builder and prebuilt images for microVM sandboxes

Status: plan (2026-12-16).

## Goal

Agents get a ready development environment, run as a microVM. Two ways to get one:

- **Pick what you need.** An interactive builder (`sax cm image new`) asks for a name, then lets you pick languages, tools and agent CLIs from multi-select lists, and builds the image.
- **Take a prebuilt one.** A few images are published and rebuilt every week, with packages updated.

Every image is an **OCI image**:
- It runs as its own microVM with `sax cm sandbox run --vm IMAGE`: saxvm, behind the egress proxy and the credential proxy.
- It also runs as a plain sandbox, a plain container, or under Docker.
- It is pushed to any registry.

## Decisions (2026-12-16)

| | Decision |
|---|---|
| Format | OCI image, built by `sax cm build` (BuildKit). No raw VM disk. |
| Version managers | Chosen at build time, one of three styles (below). |
| Agent CLIs | Claude Code, Codex CLI, Gemini CLI, GitHub Copilot CLI. |
| Distribution | The builder, plus prebuilt images on ghcr rebuilt weekly. |

## The three version-manager styles

The builder asks which style to use. Every component in the catalogue knows how to install itself in each style.

| Language | `native` | `mise` | `native-pyenv` |
|---|---|---|---|
| Node / JS / TS | nvm | mise | nvm |
| Python | uv (`uv python install`) | mise | pyenv |
| Rust | rustup | mise (rustup underneath) | rustup |
| Go | official tarball, other versions via `golang.org/dl` | mise | official tarball |
| Java (phase 5) | SDKMAN | mise | SDKMAN |
| Ruby (phase 5) | rbenv | mise | rbenv |

Agents mostly run commands without a login shell, so nvm, pyenv and rbenv can't rely on shell init. Every style puts the default version on `PATH` through `ENV` (mise: its shims directory). That way `node`, `python` and `cargo` work in `sax cm sandbox run IMAGE node -v` with no profile sourced. The shell profile still loads each manager for switching versions inside the VM.

## What an image is

- **Base:** Debian 13 slim (glibc, for nvm, prebuilt wheels and rustup). Ubuntu 24.04 is offered as an alternative. The build runs `apt-get upgrade`.
- **User:** a non-root `agent` user (uid 1000) with home `/home/agent`. Version managers are installed per user. `sudo` is off by default, as an option.
- **Always present:** git, curl, ca-certificates, bash, less, procps, and build-essential when a language needs it.
- **Tools** (multi-select): gh, ripgrep, fd, jq, yq, make, cmake, sqlite3, zsh, tmux, vim/nano, Playwright with Chromium (large: marked as such).
- **Agent CLIs** (multi-select):
  - Claude Code: native installer, no Node needed.
  - Codex CLI: `@openai/codex`.
  - Gemini CLI: `@google/gemini-cli`.
  - Copilot CLI: `@github/copilot`.
  - Picking an npm-based agent adds Node automatically.
- **Labels:**
  - `io.sax.image.recipe`: the recipe, as JSON.
  - `io.sax.image.presets`: the egress presets the image's tools need (npm, pypi, crates, go, github, anthropic, …).
- **Checks:** every component has a check command (`node -v`, `uv --version`, `claude --version`). The build's last step runs them all and fails if one fails, so a broken image is never tagged.

## The recipe

The builder saves what you picked as `sax-image.yaml`, so a build can be repeated, reviewed and committed:

```yaml
name: agent-web            # image name: sax-agent/agent-web
base: debian-13
versions: native           # native | mise | native-pyenv
languages:
  node: lts                # lts, latest, or a version (22, 22.11.0)
  typescript: latest       # tsc, tsx; needs node
  python: "3.13"
tools: [gh, ripgrep, jq]
agents: [claude-code, codex]
sudo: false
```

## Commands

The new group is `sax cm image`, short form `sxcm img`.

```
sax cm image new [--from sax-image.yaml]     the builder: asks, saves the recipe, builds
sax cm image build [-f sax-image.yaml] [-t TAG] [--refresh] [--machine M]
sax cm image dockerfile [-f sax-image.yaml]  print the generated Dockerfile
sax cm image catalog                         languages, tools and agents, with versions
```

- `--refresh` builds without cache, to pick up updated packages and the newest LTS versions.
- `sax cm build` has no `--platform` or `--push` yet, so phase 1 builds for the machine's own architecture. Push with the Docker CLI on the machine's context (`sax cm context`). `--push` and `--platform` come with phase 4.
- Running an image stays with sandboxes: `sax cm sandbox run --vm --allow-preset image sax-agent/agent-web claude`. `--allow-preset image` allows the hosts from the image's `io.sax.image.presets` label. Nothing is allowed by default, as today.

### The builder (`sax cm image new`)

A bubbletea form, one step per screen (bubbletea is already a dependency of sax):

1. **Name.** Validated as an image name.
2. **Base.** Debian 13 or Ubuntu 24.04.
3. **Version-manager style.** native, mise, or native with pyenv.
4. **Languages** (multi-select). Then a version for each one picked: default lts or latest, editable.
5. **Tools** (multi-select).
6. **Agent CLIs** (multi-select).
7. **Options.** sudo on or off.
8. **Summary.** The recipe, the image size estimate, and the dependencies added automatically (Node for Codex). Then: save the recipe, build, or build and push.

`--from` starts from a recipe, to edit it. Without a terminal, `new` refuses and points to `build -f`.

## Where the code goes

- **`internal/agentimage`** (new, pure Go, no I/O):
  - **The catalogue:** components as Go data (`catalog.go`). Each component has its install steps per style, dependencies, check commands, egress presets and size hint. The version managers' versions are pinned there.
  - **The recipe:** parse and validate.
  - **`Dockerfile(recipe)`:** deterministic output, with steps ordered so the BuildKit cache is reused across recipes.
  - Fully unit-tested, with golden Dockerfiles per style.
- **`cmd_cm_image.go`** (cm module): the commands. `build` writes the Dockerfile into a temporary context and runs the existing `sax cm build` path.
- **`cmd_cm_image_form.go`:** the builder's form.
- **`internal/sandbox/presets.go`:** new presets for the new agents:
  - `google`: generativelanguage.googleapis.com and the Gemini CLI's auth hosts.
  - `copilot`: api.githubcopilot.com and friends.
  - `image`: read from the label.
- **MCP:** `sax_cm_image_build` (from a recipe) and `sax_cm_image_catalog`, so an agent can make its own image.

## Prebuilt images

Published to `ghcr.io/asctheone/sax-agent`, for linux/arm64 and linux/amd64:

| Tag | Contents |
|---|---|
| `base` | Debian 13, the always-present tools, gh, ripgrep, jq |
| `node` | base + Node LTS, TypeScript, pnpm |
| `python` | base + Python 3.13 via uv |
| `full` | Node, TypeScript, Python, Go, Rust + the four agent CLIs |

- **Tags:** each tag also exists per style (`full-mise`, `full-pyenv`) and dated (`full-2026-12-21`). The plain tag moves to the newest build.
- **Weekly workflow** (`agent-images.yml`):
  - It runs `build --refresh` from the recipes in `images/`, natively on GitHub's arm64 and amd64 runners.
  - It runs every check, attaches an SBOM and provenance (BuildKit attestations), and pushes.
  - It needs no secret beyond `GITHUB_TOKEN` (packages: write).

## Phases

1. **Generator and `build`.** Done (2026-12-16): `internal/agentimage`, `sax cm image build|dockerfile|catalog`, the recipes `images/full-{native,mise,pyenv}.yaml`, and `agent-images.yml`, which builds each on amd64 and arm64 and runs an agent's plain exec against it.
   - The catalogue, recipe and Dockerfile generator, with the three styles.
   - Components: Node/TS, Python, Go, Rust, the always-present tools, gh/ripgrep/jq/fd, and the four agent CLIs.
   - Commands: `sax cm image build`, `dockerfile`, `catalog`.
   - CI builds one recipe per style on Linux and runs the checks.
2. **The builder.** `sax cm image new`, with `--from`. Done (2026-12-16): `internal/imageform`, a bubbletea form with one screen per question and the summary (size, what's added, the network presets). It saves the recipe (`-o`, or `--from`'s file; it won't overwrite another file without `--force`), then builds it or not.
3. **Sandbox integration.**
   - The image's labels feed `--allow-preset image`.
   - The `google` and `copilot` presets.
   - A sandbox started from an agent image uses the `agent` user and `/home/agent`.
   - The MCP tools.
   - Done (2026-12-16): `@image` / `--allow-preset image` reads `io.sax.image.presets` from the image when the sandbox starts (only known presets: a label naming a host or `*` is refused; policy changes refuse `@image`). The `google` and `copilot` presets. The image's `USER agent` applies unless `-u` overrides it, so no change was needed there. MCP tools `sax_cm_image_catalog`, `sax_cm_image_dockerfile`, `sax_cm_image_build`, and `allow_preset ["image"]` on `sax_cm_sandbox_run`.
4. **Prebuilt images.** The `images/` recipes, the weekly workflow, and ghcr publishing.
   - Done (2026-12-16):
     - `sax cm build` takes `--platform`, `--push`, `--sbom` and `--provenance`.
     - `sax cm image build` takes `--platform` and `--push` (which adds an SBOM and max provenance, and needs `-t`).
     - Recipes `base`, `node` and `python` join the three `full` ones; a recipe's name is its tag.
     - `agent-images.yml` builds and tests every recipe on both architectures for PRs and main. Weekly (Mondays) or on a manual run with `publish`, it rebuilds without the cache, pushes each architecture by digest with an SBOM and provenance, then tags `RECIPE` and `RECIPE-YYYY-MM-DD` over both.
     - The MCP build tool doesn't push: publishing stays a person's call.
     - New ghcr packages start private: the package is made public once, by hand, after the first publish.
5. **More components.** Java, Ruby, Bun, Deno, PHP, .NET, C/C++ (clang, cmake), Zig, and Playwright.
   - Done (2026-12-16), in `internal/agentimage/catalog_more.go`:

     | Component | Native | mise |
     |---|---|---|
     | java | Temurin JDK from Adoptium's API, sha256 checked, in /opt/java | `java@temurin-N` |
     | ruby | rbenv + ruby-build (compiled) | `ruby@V` (compiled) |
     | bun | bun.sh's installer | `bun@V` |
     | deno | GitHub release zip, sha256 checked | `deno@V` |
     | php | the distribution's, with Composer (installer signature checked) | the same |
     | dotnet | dotnet-install.sh (LTS, STS, a channel or an SDK version) | the same |
     | zig | ziglang.org's index, sha256 checked | `zig@V` |

   - **Versions:**
     - Java takes a feature release (21, 25, lts, latest).
     - Bun and Deno take an exact version or latest in the native style.
     - PHP takes only latest; any other version is refused.
   - **Tools:**
     - `clang` adds clangd, clang-format and lld.
     - `playwright` installs Chromium as the agent. A new kind of step, `Late`, then runs as root after the user steps: Playwright's `install-deps`, through the same node and version. Its check takes a real screenshot.
   - **Presets:** `deno`, `nuget` and `packagist` are new.
   - **CI:** the CI-only recipes `images/test/more-native.yaml` (Debian 13) and `more-mise.yaml` (Ubuntu 24.04) build every new component on both architectures; they are never published.

## Risks

- **Size.** `full` with Rust and Playwright can pass 3 GB. Ways to keep it down:
  - Rust's minimal profile.
  - Playwright as its own choice.
  - Caches cleaned in the same layer.
  - The size estimate shown in the builder.

  A big image costs pull time; the microVM's boot doesn't grow with it.
- **Moving targets.**
  - nvm, uv, rustup and the agent CLIs change their install scripts.
  - Versions are pinned in the catalogue: the version-manager releases, and installer checksums where they publish them.
  - The weekly build fails loudly when an installer breaks.
- **amd64 on a Mac.** It builds under emulation and is slow, so the builder defaults to the machine's own arch. The prebuilt images come from CI.
- **Agent auth inside the VM.** The keys stay on the host through the credential proxy (`--cred`). The image holds no secret: checked by a test on the generated Dockerfile, which has no `ARG`/`ENV` of a secret.
