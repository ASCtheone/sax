//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/asc/sax/internal/agentimage"
)

const cmImageUsage = `usage: sax cm image new [--from FILE] [-o FILE] [--force] [-t TAG] [--machine M]
       sax cm image build [-f sax-image.yaml] [-t TAG] [--refresh] [--machine M]
                          [--platform P,...] [--push]
       sax cm image dockerfile [-f sax-image.yaml]
       sax cm image catalog

An agent image is a development environment for agents: a base, a
version-manager style, and the languages, tools and agent CLIs a recipe
(sax-image.yaml) picks. It is an OCI image; run it as a microVM sandbox:
sax cm sandbox run --vm sax-agent/NAME. Prebuilt ones, rebuilt weekly:
ghcr.io/asctheone/sax-agent:base, node, python, full (full-mise, full-pyenv).

new         the builder: asks for a name, a base, the version managers, the
            languages and their versions, tools and agent CLIs, then saves
            the recipe (sax-image.yaml, or --from's file) and builds it.
build       builds the recipe (default ./sax-image.yaml) on the machine's
            BuildKit as sax-agent/NAME (-t: another tag). --refresh builds
            without the cache, for updated packages and the newest versions.
            --platform builds for others too (linux/amd64,linux/arm64; the
            machine keeps its own); --push sends the image to -t's registry
            with an SBOM and provenance.
dockerfile  prints the Dockerfile the recipe makes.
catalog     what a recipe can pick, and the version-manager styles.

A recipe:
  name: web
  versions: native        # native (nvm, uv, rustup), mise, native-pyenv
  languages: {node: lts, typescript: latest, python: "3.13"}
  tools: [gh, ripgrep]
  agents: [claude-code, codex]

short form: img (image).`

// doCMImage is sax cm image. build runs sax cm build with its arguments.
func doCMImage(args []string, out, errOut io.Writer, build func([]string) int) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, helpText("cm", cmImageUsage))
		return 2
	}
	switch args[0] {
	case "new":
		return cmImageNew(args[1:], out, errOut, build)
	case "build":
		return cmImageBuild(args[1:], out, errOut, build)
	case "dockerfile":
		return cmImageDockerfile(args[1:], out, errOut)
	case "catalog":
		cmImageCatalog(out)
		return 0
	case "help", "-h", "--help":
		fmt.Fprintln(out, helpText("cm", cmImageUsage))
		return 0
	}
	fmt.Fprintf(errOut, "%s: unknown command %q\n%s\n", says("cm", "sax cm image"), args[0], helpText("cm", cmImageUsage))
	return 2
}

// imageFlags are the flags image's commands share.
type imageFlags struct {
	file, tag, machine string
	platform           string // --platform, passed to sax cm build
	refresh, push      bool
}

func parseImageFlags(cmd string, args []string, errOut io.Writer, withBuild bool) (imageFlags, error) {
	var f imageFlags
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&f.file, "f", agentimage.RecipeFile, "the recipe")
	if withBuild {
		fs.StringVar(&f.tag, "t", "", "the image's tag (default sax-agent/NAME)")
		fs.StringVar(&f.machine, "machine", "default", "the machine to build on")
		fs.BoolVar(&f.refresh, "refresh", false, "build without the cache")
		fs.StringVar(&f.platform, "platform", "", "platforms to build, such as linux/amd64,linux/arm64")
		fs.BoolVar(&f.push, "push", false, "push to the -t registry, with an SBOM and provenance")
	}
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	var err error
	switch {
	case fs.NArg() > 0:
		err = fmt.Errorf("unexpected %q", fs.Arg(0))
	case f.push && f.tag == "":
		// sax-agent/NAME would mean Docker Hub's sax-agent account
		err = errors.New("--push needs -t REGISTRY/NAME:TAG")
	}
	if err != nil {
		fmt.Fprintln(errOut, says("cm", "sax cm image "+cmd+": "+err.Error()))
	}
	return f, err
}

// readRecipe reads and checks the recipe file.
func readRecipe(file string) (agentimage.Recipe, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return agentimage.Recipe{}, fmt.Errorf("no recipe %s: write one (sax cm image help shows an example)", file)
	}
	if err != nil {
		return agentimage.Recipe{}, err
	}
	r, err := agentimage.ParseRecipe(data)
	if err != nil {
		return agentimage.Recipe{}, fmt.Errorf("%s: %w", file, err)
	}
	return r, nil
}

func cmImageDockerfile(args []string, out, errOut io.Writer) int {
	f, err := parseImageFlags("dockerfile", args, errOut, false)
	if err != nil {
		return 2
	}
	r, err := readRecipe(f.file)
	if err != nil {
		fmt.Fprintln(errOut, says("cm", "sax cm image: "+err.Error()))
		return 1
	}
	d, err := r.Dockerfile()
	if err != nil {
		fmt.Fprintln(errOut, says("cm", "sax cm image: "+err.Error()))
		return 1
	}
	fmt.Fprint(out, d)
	return 0
}

func cmImageBuild(args []string, out, errOut io.Writer, build func([]string) int) int {
	f, err := parseImageFlags("build", args, errOut, true)
	if err != nil {
		return 2
	}
	r, err := readRecipe(f.file)
	if err != nil {
		fmt.Fprintln(errOut, says("cm", "sax cm image: "+err.Error()))
		return 1
	}
	d, err := r.Dockerfile()
	if err != nil {
		fmt.Fprintln(errOut, says("cm", "sax cm image: "+err.Error()))
		return 1
	}
	dir, err := os.MkdirTemp("", "sax-image-")
	if err != nil {
		return cmFail(err)
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(d), 0o644); err != nil {
		return cmFail(err)
	}
	tag := f.tag
	if tag == "" {
		tag = r.Image()
	}
	fmt.Fprintf(out, "building %s (%s, %s style, about %d MB)\n", tag, r.Base, r.Versions, r.SizeMB())
	buildArgs := []string{"--machine", f.machine, "-t", tag}
	if f.refresh {
		buildArgs = append(buildArgs, "--no-cache", "--pull")
	}
	if f.platform != "" {
		buildArgs = append(buildArgs, "--platform", f.platform)
	}
	if f.push {
		buildArgs = append(buildArgs, "--push", "--sbom", "--provenance=mode=max")
	}
	if code := build(append(buildArgs, dir)); code != 0 {
		return code
	}
	if f.push {
		fmt.Fprintf(out, "pushed %s\n", tag)
	}
	fmt.Fprintf(out, "built %s (needs %s): sax cm sandbox run --vm --allow-preset image %s\n", tag, strings.Join(r.Presets(), ","), tag)
	return 0
}

func cmImageCatalog(out io.Writer) {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, kind := range []agentimage.Kind{agentimage.Language, agentimage.Tool, agentimage.Agent} {
		fmt.Fprintf(w, "%sS\n", strings.ToUpper(string(kind)))
		for _, c := range agentimage.Catalog() {
			if c.Kind != kind {
				continue
			}
			version := c.Default
			if version == "" {
				version = "-"
			}
			fmt.Fprintf(w, "  %s\t%s\t~%d MB\t%s\n", c.Name, version, c.SizeMB, c.Summary)
		}
		fmt.Fprintln(w)
	}
	w.Flush()
	fmt.Fprintln(out, "VERSION STYLES (versions:)")
	fmt.Fprintln(out, "  native        nvm (node), uv (python), rustup (rust), Go's tarball")
	fmt.Fprintln(out, "  mise          mise for every language")
	fmt.Fprintln(out, "  native-pyenv  native, with pyenv for python")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Language versions: lts, latest, or a version (22, 3.13, 1.25.4).")
}
