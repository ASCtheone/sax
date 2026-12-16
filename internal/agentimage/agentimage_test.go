package agentimage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func mustParse(t *testing.T, y string) Recipe {
	t.Helper()
	r, err := ParseRecipe([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func mustDockerfile(t *testing.T, r Recipe) string {
	t.Helper()
	d, err := r.Dockerfile()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestParseRecipeDefaults(t *testing.T) {
	r := mustParse(t, "name: web\nlanguages:\n  node:\n  python: \"3.13\"\n")
	if r.Base != Debian13 || r.Versions != Native {
		t.Errorf("defaults: %+v", r)
	}
	if r.Languages["node"] != "lts" || r.Languages["python"] != "3.13" {
		t.Errorf("languages = %v", r.Languages)
	}
	if r.Image() != "sax-agent/web" {
		t.Errorf("image = %s", r.Image())
	}
}

func TestParseRecipeRejects(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"unknown field", "name: a\nlangs: {}\n", "field langs not found"},
		{"bad name", "name: My Image\ntools: [gh]\n", `name "My Image"`},
		{"no name", "tools: [gh]\n", `name ""`},
		{"bad base", "name: a\nbase: arch\ntools: [gh]\n", `base "arch"`},
		{"bad style", "name: a\nversions: asdf\ntools: [gh]\n", `versions "asdf"`},
		{"unknown language", "name: a\nlanguages: {cobol: latest}\n", `no language "cobol"`},
		{"tool as language", "name: a\nlanguages: {gh: latest}\n", `no language "gh"`},
		{"hidden", "name: a\ntools: [mise]\n", `no tool "mise"`},
		{"agent as tool", "name: a\ntools: [codex]\n", `no tool "codex"`},
		{"unknown agent", "name: a\nagents: [hal]\n", `no agent "hal"`},
		{"twice", "name: a\ntools: [gh, gh]\n", "listed twice"},
		{"shell in version", "name: a\nlanguages: {node: \"22; rm -rf /\"}\n", "version"},
		{"subshell in version", "name: a\nlanguages: {go: \"$(id)\"}\n", "version"},
		{"empty", "name: a\n", "picks nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRecipe([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestResolveAddsNeedsAndManager(t *testing.T) {
	r := mustParse(t, "name: a\nversions: mise\nagents: [codex]\n")
	var names []string
	for _, in := range r.Resolve() {
		names = append(names, in.Name+"@"+in.Version)
	}
	if got := strings.Join(names, " "); got != "mise@ node@lts codex@" {
		t.Errorf("resolve = %s", got)
	}
	// a picked version wins over the default a dependency would bring
	r = mustParse(t, "name: a\nlanguages: {node: \"20\", typescript: latest}\n")
	for _, in := range r.Resolve() {
		if in.Name == "node" && in.Version != "20" {
			t.Errorf("node = %s", in.Version)
		}
	}
}

func TestDockerfilePerStyle(t *testing.T) {
	base := "name: a\nlanguages: {node: lts, python: latest, go: \"1.25\", rust: latest}\nagents: [codex, claude-code]\n"
	for _, tc := range []struct {
		style      Style
		want, lack []string
	}{
		{Native, []string{
			"nvm-sh/nvm/" + nvmVersion + "/install.sh", "nvm install --lts && nvm alias default 'lts/*'",
			"astral.sh/uv/" + uvVersion + "/install.sh", "uv python install --default",
			"--arg w go1.25", "sha256sum -c -", "sh.rustup.rs", "--default-toolchain stable",
			"npm install -g @openai/codex@latest", "claude.ai/install.sh",
			"PATH=" + Home + "/.local/bin:" + Home + "/.nvm/current/bin:/usr/local/go/bin",
		}, []string{"mise", "pyenv"}},
		{Mise, []string{
			"mise.run | MISE_VERSION=" + miseVersion, "mise use -g node@lts", "mise use -g python@latest",
			"mise use -g go@1.25", "mise use -g rust@stable", "mise use -g npm:@openai/codex@latest",
			"MISE_YES=1", Home + "/.local/share/mise/shims", `eval "$(mise activate bash)"`, "mise --version",
		}, []string{"nvm", "uv python", "rustup.rs", "go.dev/dl"}},
		{NativePyenv, []string{
			"github.com/pyenv/pyenv.git", "--branch " + pyenvVersion, "pyenv latest -k 3)", "libssl-dev",
			"PYENV_ROOT=" + Home + "/.pyenv", "nvm install --lts", "sh.rustup.rs",
		}, []string{"uv python", "mise"}},
	} {
		t.Run(string(tc.style), func(t *testing.T) {
			r := mustParse(t, base+"versions: "+string(tc.style)+"\n")
			d := mustDockerfile(t, r)
			for _, w := range tc.want {
				if !strings.Contains(d, w) {
					t.Errorf("no %q in\n%s", w, d)
				}
			}
			for _, l := range tc.lack {
				if strings.Contains(d, l) {
					t.Errorf("has %q", l)
				}
			}
		})
	}
}

func TestDockerfileShape(t *testing.T) {
	r := mustParse(t, "name: a\nbase: ubuntu-24.04\nsudo: true\nlanguages: {node: \"22\", typescript: \"5.6\"}\ntools: [fd, gh]\n")
	d := mustDockerfile(t, r)
	for _, w := range []string{
		"FROM ubuntu:24.04\n", `SHELL ["/bin/bash", "-o", "pipefail", "-c"]`,
		"apt-get upgrade -y", " fd-find gh git jq ", " sudo ",
		"userdel --remove ubuntu", "useradd --create-home --uid 1000", "/etc/sudoers.d/agent",
		"ln -sf /usr/bin/fdfind /usr/local/bin/fd", "nvm install 22 && nvm alias default 22",
		"npm install -g typescript@5.6 tsx@latest", "USER agent\n", "WORKDIR /home/agent\n",
		"RUN set -e; node --version;", "fd --version", "gh --version",
	} {
		if !strings.Contains(d, w) {
			t.Errorf("no %q in\n%s", w, d)
		}
	}
	// root work happens before USER agent, user work after
	if strings.Index(d, "ln -sf /usr/bin/fdfind") > strings.Index(d, "USER agent") ||
		strings.Index(d, "nvm install") < strings.Index(d, "USER agent") {
		t.Error("root and user steps are on the wrong side of USER agent")
	}
	if strings.Contains(mustDockerfile(t, mustParse(t, "name: a\ntools: [gh]\n")), "sudo") {
		t.Error("sudo without sudo: true")
	}
}

func TestDockerfileLabels(t *testing.T) {
	r := mustParse(t, "name: a\nlanguages: {python: latest}\nagents: [gemini]\n")
	d := mustDockerfile(t, r)
	m := regexp.MustCompile(`LABEL ` + regexp.QuoteMeta(RecipeLabel) + `=("(?:[^"\\]|\\.)*")`).FindStringSubmatch(d)
	if m == nil {
		t.Fatalf("no recipe label in\n%s", d)
	}
	raw, err := strconv.Unquote(m[1])
	if err != nil {
		t.Fatal(err)
	}
	var back Recipe
	if err := json.Unmarshal([]byte(raw), &back); err != nil || back.Name != "a" || back.Languages["python"] != "latest" {
		t.Errorf("label recipe = %+v, %v", back, err)
	}
	if !strings.Contains(d, PresetsLabel+`="google,npm,pypi"`) {
		t.Errorf("presets label in\n%s", d)
	}
}

// No secret goes into an image: agents get their keys from the sandbox's
// credential proxy.
func TestDockerfileHoldsNoSecrets(t *testing.T) {
	r := mustParse(t, "name: a\nversions: mise\nlanguages: {node: lts, python: latest, go: latest, rust: latest, typescript: latest}\ntools: [gh]\nagents: [claude-code, codex, gemini, copilot]\n")
	d := mustDockerfile(t, r)
	if regexp.MustCompile(`(?im)^\s*ARG\b|(KEY|TOKEN|SECRET|PASSWORD)=`).MatchString(d) {
		t.Errorf("a secret-like ARG or ENV in\n%s", d)
	}
}

func TestDockerfileIsDeterministic(t *testing.T) {
	y := "name: a\nlanguages: {rust: latest, node: lts, go: latest, python: latest}\ntools: [ripgrep, gh, fd]\nagents: [copilot, codex]\n"
	first := mustDockerfile(t, mustParse(t, y))
	for i := 0; i < 20; i++ {
		if d := mustDockerfile(t, mustParse(t, y)); d != first {
			t.Fatal("two Dockerfiles for one recipe")
		}
	}
}

func TestProfileLinesQuoteSafely(t *testing.T) {
	for _, c := range catalog {
		for _, s := range Styles {
			for _, l := range c.Steps(s, c.Default).Profile {
				if strings.Contains(l, "'") {
					t.Errorf("%s %s: profile line %q has a single quote", c.Name, s, l)
				}
			}
		}
	}
}

func TestCatalog(t *testing.T) {
	for _, kind := range []Kind{Language, Tool, Agent} {
		if len(Names(kind)) == 0 {
			t.Errorf("no %s", kind)
		}
	}
	if got := strings.Join(Names(Agent), ","); got != "claude-code,codex,gemini,copilot" {
		t.Errorf("agents = %s", got)
	}
	for _, c := range catalog {
		if len(c.Checks) == 0 || c.Summary == "" || c.SizeMB <= 0 {
			t.Errorf("%s: needs checks, a summary and a size", c.Name)
		}
		for _, n := range c.Needs {
			if _, ok := Lookup(n); !ok {
				t.Errorf("%s needs unknown %s", c.Name, n)
			}
		}
		if c.Kind == Language && !versionRe.MatchString(c.Default) {
			t.Errorf("%s: default version %q isn't valid", c.Name, c.Default)
		}
	}
}

func TestSizeAndPresets(t *testing.T) {
	small := mustParse(t, "name: a\ntools: [gh]\n")
	big := mustParse(t, "name: a\nlanguages: {rust: latest}\nagents: [codex]\n")
	if small.SizeMB() >= big.SizeMB() {
		t.Errorf("sizes %d, %d", small.SizeMB(), big.SizeMB())
	}
	if got := strings.Join(big.Presets(), ","); got != "crates,npm,openai" {
		t.Errorf("presets = %s", got)
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	r := mustParse(t, "name: a\nversions: native-pyenv\nlanguages: {python: \"3.12\"}\ntools: [gh]\nagents: [codex]\nsudo: true\n")
	b, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	back := mustParse(t, string(b))
	if mustDockerfile(t, back) != mustDockerfile(t, r) {
		t.Error("the marshalled recipe builds another image")
	}
}

// The recipes in images/ parse and generate.
func TestShippedRecipes(t *testing.T) {
	files, _ := filepath.Glob("../../images/*.yaml")
	tests, _ := filepath.Glob("../../images/test/*.yaml") // CI only
	files = append(files, tests...)
	if len(files) < 3 {
		t.Fatalf("recipes: %v", files)
	}
	names := map[string]string{} // a recipe's name is its published tag
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := ParseRecipe(b)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if other, ok := names[r.Name]; ok {
			t.Errorf("%s and %s are both %s", f, other, r.Name)
		}
		names[r.Name] = f
		if _, err := r.Dockerfile(); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// Node's binaries need libatomic, which slim bases lack: the node recipe
// failed in CI without it.
func TestNodeBringsLibatomic(t *testing.T) {
	for _, style := range Styles {
		r := mustParse(t, "name: n\nversions: "+string(style)+"\nlanguages: {node: lts}\n")
		if d := mustDockerfile(t, r); !strings.Contains(d, " libatomic1 ") {
			t.Errorf("%s: no libatomic1", style)
		}
	}
}
