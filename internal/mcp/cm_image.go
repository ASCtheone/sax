package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asc/sax/internal/agentimage"
	"github.com/asc/sax/internal/cmm"
)

// imageBuilder builds a Dockerfile context on a machine; tests replace it.
var imageBuilder = func(machineName string, out io.Writer) cmm.Builder { return cmmBuilder(machineName, out) }

// buildTimeout bounds sax_cm_image_build: a full image with Rust and
// every agent takes minutes, pyenv compiles Python.
const buildTimeout = 60 * time.Minute

func recipeProp() map[string]interface{} {
	return map[string]interface{}{"type": "object", "description": `The recipe, as sax-image.yaml holds it: {"name": "web", ` +
		`"base": "debian-13"|"ubuntu-24.04", "versions": "native"|"mise"|"native-pyenv", "languages": {"node": "lts", "python": "3.13"}, ` +
		`"tools": ["gh", "ripgrep"], "agents": ["claude-code", "codex"], "sudo": false}. sax_cm_image_catalog lists the names.`}
}

// recipeArg reads the recipe argument through the same parser as a
// sax-image.yaml (JSON is YAML), so it gets the same checks.
func recipeArg(a toolArgs) (agentimage.Recipe, error) {
	raw, ok := a["recipe"]
	if !ok {
		return agentimage.Recipe{}, errors.New("recipe is required")
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return agentimage.Recipe{}, err
	}
	return agentimage.ParseRecipe(data)
}

type catalogEntry struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Summary string   `json:"summary"`
	Default string   `json:"default_version,omitempty"`
	Needs   []string `json:"needs,omitempty"`
	Presets []string `json:"presets,omitempty"`
	SizeMB  int      `json:"size_mb"`
}

func imageCatalog(context.Context, toolArgs) (any, error) {
	var entries []catalogEntry
	for _, c := range agentimage.Catalog() {
		entries = append(entries, catalogEntry{Name: c.Name, Kind: string(c.Kind), Summary: c.Summary,
			Default: c.Default, Needs: c.Needs, Presets: c.Presets, SizeMB: c.SizeMB})
	}
	styles := map[string]string{
		string(agentimage.Native):      "nvm (node), uv (python), rustup (rust), Go's tarball",
		string(agentimage.Mise):        "mise for every language",
		string(agentimage.NativePyenv): "native, with pyenv for python",
	}
	return map[string]any{"components": entries, "versions": styles, "bases": agentimage.Bases,
		"version_forms": "lts, latest, or a version like 22 or 3.13.1"}, nil
}

func imageDockerfile(_ context.Context, a toolArgs) (any, error) {
	r, err := recipeArg(a)
	if err != nil {
		return nil, err
	}
	d, err := r.Dockerfile()
	if err != nil {
		return nil, err
	}
	return map[string]any{"image": r.Image(), "dockerfile": d, "size_mb": r.SizeMB(), "presets": r.Presets()}, nil
}

type imageBuildResult struct {
	Image     string   `json:"image"`
	Presets   []string `json:"presets"`
	Run       string   `json:"run"`
	Output    string   `json:"output"`
	Truncated bool     `json:"truncated,omitempty"`
}

func imageBuild(ctx context.Context, a toolArgs) (any, error) {
	r, err := recipeArg(a)
	if err != nil {
		return nil, err
	}
	d, err := r.Dockerfile()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "sax-image-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(d), 0o644); err != nil {
		return nil, err
	}
	tag := a.str("tag")
	if tag == "" {
		tag = r.Image()
	}
	argv := []string{"-t", tag}
	if a.boolean("refresh") {
		argv = append(argv, "--no-cache", "--pull")
	}
	out := newBoundedBuffer()
	if err := imageBuilder(a.machineName(), out)(ctx, append(argv, dir)); err != nil {
		return nil, fmt.Errorf("build %s: %w\n%s", tag, err, lastLines(out.String(), 40))
	}
	return imageBuildResult{Image: tag, Presets: r.Presets(), Output: out.String(), Truncated: out.Truncated(),
		Run: "sax_cm_sandbox_run with image " + tag + `, vm true and allow_preset ["image"]`}, nil
}

// lastLines is s's last n lines.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

var imageTools = []cmTool{
	{name: "sax_cm_image_catalog", desc: "What an agent image recipe can pick (sax cm image catalog): languages with their default " +
		"versions, tools, agent CLIs, what each needs and adds, the version-manager styles and the bases.",
		props: map[string]interface{}{}, run: imageCatalog},
	{name: "sax_cm_image_dockerfile", desc: "The Dockerfile an agent image recipe makes (sax cm image dockerfile), with its " +
		"image name, size estimate and the network presets it needs. Checks the recipe without building.",
		props: map[string]interface{}{"recipe": recipeProp()}, required: []string{"recipe"}, run: imageDockerfile},
	{name: "sax_cm_image_build", desc: "Build an agent image from a recipe (sax cm image build) on the machine's BuildKit: " +
		"a development environment with the languages, tools and agent CLIs picked, as sax-agent/NAME. Run it with " +
		`sax_cm_sandbox_run (vm true, allow_preset ["image"]). Takes minutes; returns the build's output (bounded).`,
		props: props("recipe", recipeProp(), "tag", stringProp("Image tag (default sax-agent/NAME)"),
			"refresh", boolProp("Build without the cache: updated packages and the newest versions")),
		required: []string{"recipe"}, timeout: buildTimeout, run: imageBuild},
}
