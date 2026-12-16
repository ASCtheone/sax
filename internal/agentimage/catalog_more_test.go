package agentimage

import (
	"strings"
	"testing"
)

// dockerfileFor is the Dockerfile of a recipe picking languages and tools,
// in style.
func dockerfileFor(t *testing.T, style string, langs map[string]string, tools ...string) string {
	t.Helper()
	y := "name: t\nversions: " + style + "\n"
	if len(langs) > 0 {
		y += "languages:\n"
		for _, n := range sortedKeys(langs) {
			y += "  " + n + ": \"" + langs[n] + "\"\n"
		}
	}
	if len(tools) > 0 {
		y += "tools: [" + strings.Join(tools, ", ") + "]\n"
	}
	return mustDockerfile(t, mustParse(t, y))
}

func wantAll(t *testing.T, what, d string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(d, w) {
			t.Errorf("%s: no %q in\n%s", what, w, d)
		}
	}
}

func TestPhase5Components(t *testing.T) {
	for name, kind := range map[string]Kind{"java": Language, "ruby": Language, "bun": Language, "deno": Language,
		"php": Language, "dotnet": Language, "zig": Language, "clang": Tool, "playwright": Tool} {
		c, ok := Lookup(name)
		if !ok || c.Kind != kind || c.Hidden {
			t.Errorf("%s: %+v %v", name, c.Kind, ok)
		}
	}
	// every component installs in every style, on every base
	for _, style := range Styles {
		for _, base := range Bases {
			for _, c := range Catalog() {
				r := Recipe{Name: "t", Base: base, Versions: style}
				switch c.Kind {
				case Language:
					r.Languages = map[string]string{c.Name: c.Default}
				case Tool:
					r.Tools = []string{c.Name}
				default:
					r.Agents = []string{c.Name}
				}
				if _, err := r.Dockerfile(); err != nil {
					t.Errorf("%s %s %s: %v", style, base, c.Name, err)
				}
			}
		}
	}
}

func TestJava(t *testing.T) {
	d := dockerfileFor(t, "native", map[string]string{"java": "lts"})
	wantAll(t, "native lts", d, "api.adoptium.net/v3/info/available_releases", ".most_recent_lts", "sha256sum -c -",
		"JAVA_HOME=/opt/java", "/opt/java/bin", "javac -version")
	d = dockerfileFor(t, "native", map[string]string{"java": "17.0.9"})
	wantAll(t, "native 17.0.9", d, "f=17 ", "api.adoptium.net/v3/assets/latest/$f/hotspot")
	d = dockerfileFor(t, "mise", map[string]string{"java": "latest"})
	wantAll(t, "mise", d, ".most_recent_feature_release", `mise use -g "java@temurin-$f"`)
}

func TestRuby(t *testing.T) {
	d := dockerfileFor(t, "native", map[string]string{"ruby": "3.3"})
	wantAll(t, "native", d, "rbenv/rbenv.git", "rbenv/ruby-build.git", `grep -E '^3\.3(\.|$)'`, `test -n "$v"`,
		"libyaml-dev", "RBENV_ROOT=", "bundle --version")
	if d := dockerfileFor(t, "native", map[string]string{"ruby": "latest"}); strings.Contains(d, `(\.|$)'`) {
		t.Error("latest filtered by a prefix")
	}
	wantAll(t, "mise", dockerfileFor(t, "mise", map[string]string{"ruby": "lts"}), "mise use -g ruby@latest", "libyaml-dev")
}

func TestBunAndDeno(t *testing.T) {
	wantAll(t, "bun native", dockerfileFor(t, "native", map[string]string{"bun": "1.2.3"}), `bash -s "bun-v1.2.3"`, "/.bun/bin")
	if d := dockerfileFor(t, "native", map[string]string{"bun": "latest"}); strings.Contains(d, "bun-v") {
		t.Error("latest asked for a version")
	}
	wantAll(t, "bun mise", dockerfileFor(t, "mise", map[string]string{"bun": "latest"}), "mise use -g bun@latest")
	wantAll(t, "deno native", dockerfileFor(t, "native", map[string]string{"deno": "2.1.4"}),
		"denoland/deno/releases/download/v2.1.4", ".sha256sum", "sha256sum -c -", "DENO_NO_UPDATE_CHECK=1")
	wantAll(t, "deno latest", dockerfileFor(t, "native", map[string]string{"deno": "lts"}), "denoland/deno/releases/latest/download")
	wantAll(t, "deno mise", dockerfileFor(t, "mise", map[string]string{"deno": "2"}), "mise use -g deno@2")
}

func TestPHPIsTheDistributions(t *testing.T) {
	for _, style := range []string{"native", "mise"} {
		d := dockerfileFor(t, style, map[string]string{"php": "latest"})
		wantAll(t, style, d, "php-cli", "composer.github.io/installer.sig", "sha384sum -c -", "composer --version")
	}
	r := mustParse(t, "name: t\nlanguages: {php: lts}\n")
	r.Languages["php"] = "8.3"
	if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "version") || !strings.Contains(err.Error(), "distribution") {
		t.Errorf("php 8.3: %v", err)
	}
}

func TestDotnetChannels(t *testing.T) {
	for v, want := range map[string]string{"lts": "--channel LTS", "latest": "--channel STS", "8": "--channel 8.0",
		"9.0": "--channel 9.0", "8.0.404": "--version 8.0.404"} {
		d := dockerfileFor(t, "native", map[string]string{"dotnet": v})
		wantAll(t, "dotnet "+v, d, want, "dotnet-install.sh", "DOTNET_ROOT=", "DOTNET_CLI_TELEMETRY_OPTOUT=1", "libicu")
	}
}

func TestZig(t *testing.T) {
	wantAll(t, "zig", dockerfileFor(t, "native", map[string]string{"zig": "0.14"}),
		"ziglang.org/download/index.json", "--arg w 0.14", "sha256sum -c -", "/usr/local/zig")
	wantAll(t, "zig latest", dockerfileFor(t, "native", map[string]string{"zig": "latest"}), "--arg w ''")
	wantAll(t, "zig mise", dockerfileFor(t, "mise", map[string]string{"zig": "latest"}), "mise use -g zig@latest")
}

func TestPlaywrightRunsRootStepsLate(t *testing.T) {
	for _, style := range []string{"native", "mise"} {
		d := dockerfileFor(t, style, nil, "playwright")
		wantAll(t, style, d, "playwright install chromium", "install-deps chromium", "playwright screenshot")
		user := strings.Index(d, "playwright install chromium")
		late := strings.Index(d, "install-deps chromium")
		root := strings.LastIndex(d[:late], "USER root")
		back := strings.Index(d[late:], "USER agent")
		checks := strings.Index(d, "# every component must work")
		if user < 0 || root < user || back < 0 || late+back > checks {
			t.Errorf("%s: the late root step isn't between the user steps and the checks:\n%s", style, d)
		}
		if !strings.Contains(d, "# node") {
			t.Errorf("%s: playwright without node", style)
		}
	}
	// without a late step, the Dockerfile never goes back to root
	if d := dockerfileFor(t, "native", map[string]string{"node": "lts"}); strings.Contains(d, "USER root") {
		t.Error("USER root without a late step")
	}
}
