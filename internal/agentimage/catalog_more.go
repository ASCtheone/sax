package agentimage

import (
	"fmt"
	"strings"
)

// More languages and tools (phase 5 of docs/plan/sax-agent-images.md).
// Each downloads from its project's own release index and checks the
// archive's checksum where the project publishes one.

// latestWord says whether v asks for the newest release (lts or latest).
func latestWord(v string) bool { return v == "lts" || v == "latest" }

// archCase sets $a from dpkg's architecture: amd64's and arm64's names.
func archCase(amd64, arm64 string) string {
	return fmt.Sprintf(`case $(dpkg --print-architecture) in amd64) a=%s;; arm64) a=%s;; *) echo "unsupported architecture" >&2; exit 1;; esac`, amd64, arm64)
}

// javaFeature sets $f, the Java feature release for v: Adoptium's newest
// LTS or newest release, or v's first number.
func javaFeature(v string) string {
	switch v {
	case "lts":
		return `f=$(curl -fsSL https://api.adoptium.net/v3/info/available_releases | jq -r .most_recent_lts)`
	case "latest":
		return `f=$(curl -fsSL https://api.adoptium.net/v3/info/available_releases | jq -r .most_recent_feature_release)`
	}
	return "f=" + strings.SplitN(v, ".", 2)[0] + " "
}

var java = Component{
	Name: "java", Kind: Language, Default: "lts", SizeMB: 350,
	Summary: "Java: the Eclipse Temurin JDK (a feature release: 21, 25, lts)",
	Presets: []string{"maven"},
	Checks:  []string{"java -version", "javac -version"},
	Steps: func(s Style, v string) Steps {
		if s == Mise {
			return Steps{User: []string{javaFeature(v) + ` && mise use -g "java@temurin-$f"`}}
		}
		return Steps{
			Root: []string{
				archCase("x64", "aarch64"),
				javaFeature(v),
				`curl -fsSL "https://api.adoptium.net/v3/assets/latest/$f/hotspot?os=linux&architecture=$a&image_type=jdk&vendor=eclipse" -o /tmp/jdk.json`,
				`url=$(jq -r '.[0].binary.package.link' /tmp/jdk.json) && sum=$(jq -r '.[0].binary.package.checksum' /tmp/jdk.json)`,
				`curl -fsSLo /tmp/jdk.tgz "$url" && echo "$sum  /tmp/jdk.tgz" | sha256sum -c -`,
				`mkdir -p /opt/java && tar -C /opt/java --strip-components=1 -xzf /tmp/jdk.tgz && rm /tmp/jdk.tgz /tmp/jdk.json`,
			},
			Path: []string{"/opt/java/bin"},
			Env:  []string{"JAVA_HOME=/opt/java"},
		}
	},
}

// rubyBuildDeps are what ruby-build needs to compile Ruby.
var rubyBuildDeps = []string{"build-essential", "autoconf", "libssl-dev", "libyaml-dev", "zlib1g-dev", "libffi-dev",
	"libgmp-dev", "libreadline-dev"}

var ruby = Component{
	Name: "ruby", Kind: Language, Default: "latest", SizeMB: 300,
	Summary: "Ruby with gem and bundler (rbenv or mise, compiled)",
	Presets: []string{"rubygems"},
	Checks:  []string{"ruby --version", "gem --version", "bundle --version"},
	Steps: func(s Style, v string) Steps {
		if s == Mise {
			st := miseUse("ruby@" + orLatest(v))
			st.Apt = rubyBuildDeps
			return st
		}
		root := Home + "/.rbenv"
		pick := `rbenv install -L | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$'`
		if !latestWord(v) {
			pick += ` | grep -E '^` + strings.ReplaceAll(v, ".", `\.`) + `(\.|$)'`
		}
		return Steps{
			Apt: rubyBuildDeps,
			User: []string{
				"git clone --quiet --depth 1 https://github.com/rbenv/rbenv.git " + root,
				"git clone --quiet --depth 1 https://github.com/rbenv/ruby-build.git " + root + "/plugins/ruby-build",
				`v=$(` + pick + ` | sort -V | tail -1) && test -n "$v" && rbenv install "$v" && rbenv global "$v"`,
			},
			Path:    []string{root + "/shims", root + "/bin"},
			Env:     []string{"RBENV_ROOT=" + root},
			Profile: []string{`eval "$(rbenv init - bash)"`},
		}
	},
}

var bun = Component{
	Name: "bun", Kind: Language, Default: "latest", SizeMB: 100,
	Summary: "Bun, the JavaScript runtime (an exact version, or latest)",
	Presets: []string{"npm"},
	Checks:  []string{"bun --version"},
	Steps: func(s Style, v string) Steps {
		if s == Mise {
			return miseUse("bun@" + orLatest(v))
		}
		install := "curl -fsSL https://bun.sh/install | bash"
		if !latestWord(v) {
			install += ` -s "bun-v` + v + `"`
		}
		return Steps{User: []string{install}, Path: []string{Home + "/.bun/bin"}}
	},
}

var deno = Component{
	Name: "deno", Kind: Language, Default: "latest", SizeMB: 120,
	Summary: "Deno, the JavaScript and TypeScript runtime (an exact version, or latest)",
	Presets: []string{"deno", "npm"},
	Checks:  []string{"deno --version"},
	Steps: func(s Style, v string) Steps {
		env := []string{"DENO_NO_UPDATE_CHECK=1"}
		if s == Mise {
			st := miseUse("deno@" + orLatest(v))
			st.Env = env
			return st
		}
		base := "https://github.com/denoland/deno/releases/latest/download"
		if !latestWord(v) {
			base = "https://github.com/denoland/deno/releases/download/v" + v
		}
		return Steps{
			Root: []string{
				archCase("x86_64-unknown-linux-gnu", "aarch64-unknown-linux-gnu"),
				`curl -fsSLo /tmp/deno.zip "` + base + `/deno-$a.zip"`,
				`curl -fsSL "` + base + `/deno-$a.zip.sha256sum" | awk '{print $1 "  /tmp/deno.zip"}' | sha256sum -c -`,
				"unzip -q -o /tmp/deno.zip -d /usr/local/bin && rm /tmp/deno.zip",
			},
			Env: env,
		}
	},
}

// php comes from the distribution in every style: neither a version
// manager nor mise installs it without compiling it.
var php = Component{
	Name: "php", Kind: Language, Default: "latest", SizeMB: 60, DistroOnly: true,
	Summary: "PHP (the distribution's) with Composer",
	Presets: []string{"packagist", "github"},
	Checks:  []string{"php --version", "composer --version"},
	Steps: func(Style, string) Steps {
		return Steps{
			Apt: []string{"php-cli", "php-curl", "php-intl", "php-mbstring", "php-xml", "php-zip"},
			Root: []string{
				"curl -fsSLo /tmp/composer-setup.php https://getcomposer.org/installer",
				`echo "$(curl -fsSL https://composer.github.io/installer.sig)  /tmp/composer-setup.php" | sha384sum -c -`,
				"php /tmp/composer-setup.php --quiet --install-dir=/usr/local/bin --filename=composer && rm /tmp/composer-setup.php",
			},
		}
	},
}

// dotnetSelect is dotnet-install.sh's choice for v: a channel (LTS, STS
// or 8.0), or an exact SDK version.
func dotnetSelect(v string) string {
	switch {
	case v == "lts":
		return "--channel LTS"
	case v == "latest":
		return "--channel STS"
	case strings.Count(v, ".") >= 2:
		return "--version " + v
	case !strings.Contains(v, "."):
		return "--channel " + v + ".0"
	}
	return "--channel " + v
}

// dotnet installs with Microsoft's script in every style: it is .NET's
// own version manager.
var dotnet = Component{
	Name: "dotnet", Kind: Language, Default: "lts", SizeMB: 700,
	Summary: ".NET SDK (C#, F#) with dotnet-install",
	Presets: []string{"nuget"},
	Checks:  []string{"dotnet --version"},
	Steps: func(_ Style, v string) Steps {
		root := Home + "/.dotnet"
		return Steps{
			Apt: []string{"libstdc++6"},
			// ICU is libicu76 on Debian 13, libicu74 on Ubuntu 24.04
			Root: []string{`export DEBIAN_FRONTEND=noninteractive && apt-get update && ` +
				`apt-get install -y --no-install-recommends "$(apt-cache search --names-only '^libicu[0-9]+$' | cut -d' ' -f1 | sort -V | tail -1)" && ` +
				`rm -rf /var/lib/apt/lists/*`},
			User: []string{
				"curl -fsSLo /tmp/dotnet-install.sh https://dot.net/v1/dotnet-install.sh",
				"bash /tmp/dotnet-install.sh " + dotnetSelect(v) + " --install-dir " + root + " && rm /tmp/dotnet-install.sh",
			},
			Path: []string{root, root + "/tools"},
			Env:  []string{"DOTNET_ROOT=" + root, "DOTNET_CLI_TELEMETRY_OPTOUT=1", "DOTNET_NOLOGO=1"},
		}
	},
}

var zig = Component{
	Name: "zig", Kind: Language, Default: "latest", SizeMB: 300,
	Summary: "Zig",
	Checks:  []string{"zig version"},
	Steps: func(s Style, v string) Steps {
		if s == Mise {
			return miseUse("zig@" + orLatest(v))
		}
		want := "''"
		if !latestWord(v) {
			want = v
		}
		// the newest release that is, or starts, the version asked for
		return Steps{
			Root: []string{
				archCase("x86_64", "aarch64"),
				"curl -fsSL https://ziglang.org/download/index.json -o /tmp/zig.json",
				`v=$(jq -r --arg w ` + want + ` '[keys[] | select(. != "master") | select($w == "" or . == $w or startswith($w + "."))]` +
					` | sort_by(split(".") | map(tonumber? // 0)) | last' /tmp/zig.json) && test "$v" != null`,
				`url=$(jq -r --arg v "$v" --arg t "$a-linux" '.[$v][$t].tarball' /tmp/zig.json) && sum=$(jq -r --arg v "$v" --arg t "$a-linux" '.[$v][$t].shasum' /tmp/zig.json)`,
				`curl -fsSLo /tmp/zig.tar.xz "$url" && echo "$sum  /tmp/zig.tar.xz" | sha256sum -c -`,
				"mkdir -p /usr/local/zig && tar -C /usr/local/zig --strip-components=1 -xJf /tmp/zig.tar.xz && rm /tmp/zig.tar.xz /tmp/zig.json",
			},
			Path: []string{"/usr/local/zig"},
		}
	},
}

// playwright installs as the agent, browser included; its system
// libraries need root afterwards, through the same node and version.
var playwright = Component{
	Name: "playwright", Kind: Tool, SizeMB: 900,
	Summary: "Playwright with Chromium, for browser tests and agents' browsing",
	Needs:   []string{"node"},
	Checks:  []string{"playwright --version", "playwright screenshot --browser chromium about:blank /tmp/pw.png", "rm /tmp/pw.png"},
	Steps: func(s Style, _ string) Steps {
		st := npmGlobal(s, "playwright@latest")
		st.User = append(st.User,
			"playwright install chromium",
			`node -p process.execPath > /tmp/sax-node && playwright --version | awk '{print $2}' > /tmp/sax-playwright`)
		st.Late = []string{
			`node=$(cat /tmp/sax-node) && v=$(cat /tmp/sax-playwright)`,
			`PATH="$(dirname "$node"):$PATH" npx --yes "playwright@$v" install-deps chromium`,
			"rm -rf /tmp/sax-node /tmp/sax-playwright /root/.npm /var/lib/apt/lists/*",
		}
		return st
	},
}

var clang = aptTool("clang", "clang, clangd, clang-format and lld", 500, "clang --version", "clang", "clangd", "clang-format", "lld")
