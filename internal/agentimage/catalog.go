package agentimage

import (
	"fmt"
	"strings"
)

// Kind is what a component is, for the builder's lists.
type Kind string

const (
	Language Kind = "language"
	Tool     Kind = "tool"
	Agent    Kind = "agent"
)

// Pinned versions of the version managers: a new release is a change to
// review, not a surprise in a build.
const (
	nvmVersion   = "v0.42.0"
	miseVersion  = "v2026.12.10"
	uvVersion    = "0.13.16"
	pyenvVersion = "v2.9.1"
)

// Home is the agent user's home directory.
const Home = "/home/agent"

// Steps install a component in one style.
type Steps struct {
	Apt     []string // Debian/Ubuntu packages
	Root    []string // commands run as root, after apt
	User    []string // commands run as the agent user
	Late    []string // commands run as root after every user step
	Path    []string // directories for PATH, before the system's
	Env     []string // KEY=VALUE for the image
	Profile []string // lines for ~/.bashrc (interactive shells)
}

// Component is something the builder can put in an image.
type Component struct {
	Name    string
	Kind    Kind
	Summary string
	Default string   // a language's default version
	Needs   []string // components installed with this one
	Presets []string // the sandbox egress presets it needs at run time
	Checks  []string // commands that must succeed in the built image
	// SizeMB is about how much it adds, unpacked. Calibrated on the
	// full recipes' CI builds (2026-12-16): 3.7 GB (arm64) to 5.8 GB
	// (amd64) for full-native, mise and pyenv a little more.
	SizeMB int
	Hidden bool // added by a style or a dependency, never picked
	// DistroOnly: the distribution's packages, so only lts or latest
	DistroOnly bool
	// Steps installs it at version v ("" for tools and agents' latest) in
	// style s.
	Steps func(s Style, v string) Steps
}

// misePath is where mise puts its shims.
const misePath = Home + "/.local/share/mise/shims"

// mise is the component every mise-style image gets.
var mise = Component{
	Name: "mise", Kind: Tool, Hidden: true, SizeMB: 40,
	Summary: "mise, the version manager",
	Checks:  []string{"mise --version"},
	Steps: func(Style, string) Steps {
		return Steps{
			User:    []string{"curl -fsSL https://mise.run | MISE_VERSION=" + miseVersion + " MISE_INSTALL_PATH=" + Home + "/.local/bin/mise sh"},
			Path:    []string{misePath},
			Env:     []string{"MISE_YES=1"},
			Profile: []string{`eval "$(mise activate bash)"`},
		}
	},
}

// miseUse installs tools with mise use -g.
func miseUse(tools ...string) Steps {
	return Steps{User: []string{"mise use -g " + strings.Join(tools, " ")}}
}

// orLatest is v, with lts read as latest (for tools without LTS lines).
func orLatest(v string) string {
	if v == "lts" {
		return "latest"
	}
	return v
}

// npmVersion is v as an npm version: lts and latest are latest.
func npmVersion(v string) string {
	if v == "" || v == "lts" {
		return "latest"
	}
	return v
}

// npmGlobal installs npm packages: with npm itself, or as mise's npm
// backend.
func npmGlobal(s Style, pkgs ...string) Steps {
	if s == Mise {
		tools := make([]string, len(pkgs))
		for i, p := range pkgs {
			tools[i] = "npm:" + p
		}
		return miseUse(tools...)
	}
	return Steps{User: []string{"npm install -g " + strings.Join(pkgs, " ")}}
}

// nodeApt is what Node's official binaries load besides glibc: slim
// bases lack libatomic (build-essential brings it, so only images without
// it showed).
var nodeApt = []string{"libatomic1"}

var node = Component{
	Name: "node", Kind: Language, Default: "lts", SizeMB: 250,
	Summary: "Node.js with npm (JavaScript)",
	Presets: []string{"npm"},
	Checks:  []string{"node --version", "npm --version"},
	Steps: func(s Style, v string) Steps {
		if s == Mise {
			st := miseUse("node@" + v)
			st.Apt = nodeApt
			return st
		}
		install, alias := v, v
		switch v {
		case "lts":
			install, alias = "--lts", "'lts/*'"
		case "latest":
			install, alias = "node", "node"
		}
		nvm := Home + "/.nvm"
		return Steps{
			Apt: nodeApt,
			User: []string{
				"curl -fsSL https://raw.githubusercontent.com/nvm-sh/nvm/" + nvmVersion + "/install.sh | PROFILE=/dev/null bash",
				fmt.Sprintf(`. "$NVM_DIR/nvm.sh" && nvm install %s && nvm alias default %s && ln -sfn "$NVM_DIR/versions/node/$(nvm version default)" "$NVM_DIR/current"`, install, alias),
			},
			Path:    []string{nvm + "/current/bin"},
			Env:     []string{"NVM_DIR=" + nvm},
			Profile: []string{`[ -s "$NVM_DIR/nvm.sh" ] && . "$NVM_DIR/nvm.sh"`},
		}
	},
}

var typescript = Component{
	Name: "typescript", Kind: Language, Default: "latest", SizeMB: 30,
	Summary: "TypeScript: tsc, and tsx to run .ts files",
	Needs:   []string{"node"},
	Presets: []string{"npm"},
	Checks:  []string{"tsc --version", "tsx --version"},
	Steps: func(s Style, v string) Steps {
		return npmGlobal(s, "typescript@"+npmVersion(v), "tsx@latest")
	},
}

var python = Component{
	Name: "python", Kind: Language, Default: "latest", SizeMB: 250,
	Summary: "Python (uv, pyenv or mise, by style)",
	Presets: []string{"pypi"},
	Checks:  []string{"python --version", "python3 --version"},
	Steps: func(s Style, v string) Steps {
		switch s {
		case Mise:
			return miseUse("python@" + orLatest(v))
		case NativePyenv:
			prefix := v
			if v == "lts" || v == "latest" {
				prefix = "3"
			}
			root := Home + "/.pyenv"
			return Steps{
				Apt: []string{"build-essential", "libssl-dev", "zlib1g-dev", "libbz2-dev", "libreadline-dev",
					"libsqlite3-dev", "libncursesw5-dev", "xz-utils", "tk-dev", "libxml2-dev", "libxmlsec1-dev",
					"libffi-dev", "liblzma-dev"},
				User: []string{
					"git clone --quiet --depth 1 --branch " + pyenvVersion + " https://github.com/pyenv/pyenv.git " + root,
					`v=$(pyenv latest -k ` + prefix + `) && pyenv install "$v" && pyenv global "$v"`,
				},
				Path:    []string{root + "/shims", root + "/bin"},
				Env:     []string{"PYENV_ROOT=" + root},
				Profile: []string{`eval "$(pyenv init - bash)"`},
			}
		}
		version := v
		if v == "lts" || v == "latest" {
			version = ""
		}
		return Steps{
			User: []string{
				"curl -LsSf https://astral.sh/uv/" + uvVersion + "/install.sh | env UV_NO_MODIFY_PATH=1 sh",
				strings.TrimSpace("uv python install --default " + version),
			},
		}
	},
}

var golang = Component{
	Name: "go", Kind: Language, Default: "latest", SizeMB: 600,
	Summary: "Go",
	Presets: []string{"go"},
	Checks:  []string{"go version"},
	Steps: func(s Style, v string) Steps {
		gopath := Steps{Path: []string{Home + "/go/bin"}}
		if s == Mise {
			st := miseUse("go@" + orLatest(v))
			st.Path = gopath.Path
			return st
		}
		want := "go"
		if v != "lts" && v != "latest" {
			want = "go" + v
		}
		// the newest stable release that is, or starts, the version asked
		// for, checked against go.dev's sha256
		return Steps{
			Root: []string{
				`arch=$(dpkg --print-architecture) && curl -fsSL 'https://go.dev/dl/?mode=json&include=all' -o /tmp/go.json` +
					` && v=$(jq -r --arg w ` + want + ` '[.[] | select(.stable) | select($w == "go" or .version == $w or (.version | startswith($w + ".")))][0].version' /tmp/go.json)` +
					` && f="$v.linux-$arch.tar.gz"` +
					` && sum=$(jq -r --arg f "$f" '.[].files[] | select(.filename == $f) | .sha256' /tmp/go.json)` +
					` && curl -fsSLo /tmp/go.tgz "https://go.dev/dl/$f" && echo "$sum  /tmp/go.tgz" | sha256sum -c -` +
					` && tar -C /usr/local -xzf /tmp/go.tgz && rm /tmp/go.tgz /tmp/go.json`,
			},
			Path: []string{"/usr/local/go/bin", Home + "/go/bin"},
		}
	},
}

var rust = Component{
	Name: "rust", Kind: Language, Default: "latest", SizeMB: 1500,
	Summary: "Rust with cargo, rustfmt and clippy (rustup)",
	Presets: []string{"crates"},
	Checks:  []string{"cargo --version", "rustc --version"},
	Steps: func(s Style, v string) Steps {
		if v == "lts" || v == "latest" { // rustup's newest release
			v = "stable"
		}
		if s == Mise {
			st := miseUse("rust@" + v)
			st.Apt = []string{"build-essential"}
			return st
		}
		return Steps{
			Apt: []string{"build-essential"},
			User: []string{
				"curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh -s -- -y --no-modify-path --profile minimal --component rustfmt,clippy --default-toolchain " + v,
			},
			Path: []string{Home + "/.cargo/bin"},
		}
	},
}

// aptTool is a tool from the distribution's packages.
func aptTool(name, summary string, size int, check string, pkgs ...string) Component {
	return Component{
		Name: name, Kind: Tool, Summary: summary, SizeMB: size, Checks: []string{check},
		Steps: func(Style, string) Steps { return Steps{Apt: pkgs} },
	}
}

var fd = Component{
	Name: "fd", Kind: Tool, Summary: "fd, a fast find", SizeMB: 4,
	Checks: []string{"fd --version"},
	Steps: func(Style, string) Steps {
		return Steps{Apt: []string{"fd-find"}, Root: []string{"ln -sf /usr/bin/fdfind /usr/local/bin/fd"}}
	},
}

// npmAgent is an agent CLI from npm, which needs node.
func npmAgent(name, summary, pkg string, presets ...string) Component {
	return Component{
		Name: name, Kind: Agent, Summary: summary, SizeMB: 250,
		Needs: []string{"node"}, Presets: append([]string{"npm"}, presets...),
		Checks: []string{name + " --version"},
		Steps:  func(s Style, v string) Steps { return npmGlobal(s, pkg+"@latest") },
	}
}

var claudeCode = Component{
	Name: "claude-code", Kind: Agent, Summary: "Claude Code (native installer, no Node needed)", SizeMB: 250,
	Presets: []string{"anthropic"},
	Checks:  []string{"claude --version"},
	Steps: func(Style, string) Steps {
		return Steps{User: []string{"curl -fsSL https://claude.ai/install.sh | bash"}}
	},
}

// catalog is every component, in the order the Dockerfile installs them:
// version managers, languages (a language before what needs it), tools,
// agents.
var catalog = []Component{
	mise,
	node, typescript, python, golang, rust, java, ruby, bun, deno, php, dotnet, zig,
	aptTool("gh", "GitHub CLI", 50, "gh --version", "gh"),
	aptTool("ripgrep", "ripgrep (rg), a fast grep", 6, "rg --version", "ripgrep"),
	fd,
	aptTool("make", "make", 1, "make --version", "make"),
	aptTool("cmake", "CMake", 40, "cmake --version", "cmake"),
	aptTool("build-essential", "gcc, g++ and the C toolchain", 300, "gcc --version", "build-essential"),
	clang,
	aptTool("sqlite3", "the sqlite3 shell", 3, "sqlite3 --version", "sqlite3"),
	aptTool("zsh", "zsh", 8, "zsh --version", "zsh"),
	aptTool("tmux", "tmux", 2, "tmux -V", "tmux"),
	aptTool("vim", "vim", 40, "vim --version", "vim"),
	aptTool("nano", "nano", 2, "nano --version", "nano"),
	playwright,
	claudeCode,
	npmAgent("codex", "OpenAI Codex CLI", "@openai/codex", "openai"),
	npmAgent("gemini", "Google Gemini CLI", "@google/gemini-cli", "google"),
	npmAgent("copilot", "GitHub Copilot CLI", "@github/copilot", "github", "copilot"),
}

// Lookup is the component called name.
func Lookup(name string) (Component, bool) {
	for _, c := range catalog {
		if c.Name == name {
			return c, true
		}
	}
	return Component{}, false
}

// Catalog is the components a recipe can pick, in install order.
func Catalog() []Component {
	var out []Component
	for _, c := range catalog {
		if !c.Hidden {
			out = append(out, c)
		}
	}
	return out
}

// Names is the pickable components of kind.
func Names(kind Kind) []string {
	var names []string
	for _, c := range Catalog() {
		if c.Kind == kind {
			names = append(names, c.Name)
		}
	}
	return names
}
