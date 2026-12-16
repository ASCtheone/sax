// Package build runs Dockerfile builds on BuildKit: the machine's
// buildkitd, whose containerd worker stores results in the engine's
// image store, so a built image runs at once.
package build

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/distribution/reference"
	"github.com/docker/cli/cli/config"
	"github.com/moby/buildkit/client"
	"github.com/moby/buildkit/session"
	"github.com/moby/buildkit/session/auth/authprovider"
	"github.com/moby/buildkit/util/progress/progressui"
	"github.com/tonistiigi/fsutil"
	"golang.org/x/sync/errgroup"
)

// DanglingPrefix names untagged results "moby-dangling@<digest>", as
// dockerd does, so the engine keeps them and lists them as <none>.
const DanglingPrefix = "moby-dangling"

// Options is one build, as docker build takes it.
type Options struct {
	ContextDir string            // the build context, a local directory
	Dockerfile string            // path to the Dockerfile; default <context>/Dockerfile
	Tags       []string          // -t, as given (normalised here)
	BuildArgs  map[string]string // --build-arg
	Labels     map[string]string // --label
	Target     string            // --target
	NoCache    bool              // --no-cache
	Pull       bool              // --pull: always resolve base images
	Progress   string            // auto, plain, tty, quiet or rawjson
	Platforms  []string          // --platform, normalised (linux/amd64); empty: the machine's
	Push       bool              // --push: push the tags to their registry too
	SBOM       bool              // --sbom: attach an SBOM attestation
	Provenance string            // --provenance: "", "min" or "max"
}

// Result is what a build produced.
type Result struct {
	ImageID  string   // the image's digest, the engine's image ID
	Names    []string // the names it was stored under
	Warnings []string // build check warnings, one line each
}

// solveOpt maps o to BuildKit's dockerfile frontend and image exporter.
func solveOpt(o Options) (client.SolveOpt, []string, error) {
	ctxDir, err := filepath.Abs(o.ContextDir)
	if err != nil {
		return client.SolveOpt{}, nil, fmt.Errorf("context: %w", err)
	}
	if fi, err := os.Stat(ctxDir); err != nil || !fi.IsDir() {
		return client.SolveOpt{}, nil, fmt.Errorf("unable to prepare context: path %q not found", o.ContextDir)
	}
	dockerfile := o.Dockerfile
	if dockerfile == "" {
		dockerfile = defaultDockerfile(ctxDir)
	}
	if dockerfile, err = filepath.Abs(dockerfile); err != nil {
		return client.SolveOpt{}, nil, fmt.Errorf("dockerfile: %w", err)
	}
	if fi, err := os.Stat(dockerfile); err != nil || fi.IsDir() {
		return client.SolveOpt{}, nil, fmt.Errorf("failed to read dockerfile: open %s: no such file", dockerfile)
	}
	names, err := normalizeTags(o.Tags)
	if err != nil {
		return client.SolveOpt{}, nil, err
	}
	ctxFS, err := fsutil.NewFS(ctxDir)
	if err != nil {
		return client.SolveOpt{}, nil, fmt.Errorf("context: %w", err)
	}
	dfFS, err := fsutil.NewFS(filepath.Dir(dockerfile))
	if err != nil {
		return client.SolveOpt{}, nil, fmt.Errorf("dockerfile: %w", err)
	}
	// unpack stores the machine's own platform in the engine; BuildKit
	// skips it for the others
	export := client.ExportEntry{Type: client.ExporterImage, Attrs: map[string]string{"unpack": "true"}}
	if o.Push {
		export.Attrs["push"] = "true"
	}
	if len(names) > 0 {
		export.Attrs["name"] = strings.Join(names, ",")
	} else {
		export.Attrs["dangling-name-prefix"] = DanglingPrefix
	}
	return client.SolveOpt{
		Frontend:      "dockerfile.v0",
		FrontendAttrs: frontendAttrs(o, filepath.Base(dockerfile)),
		LocalMounts:   map[string]fsutil.FS{"context": ctxFS, "dockerfile": dfFS},
		Exports:       []client.ExportEntry{export},
	}, names, nil
}

// defaultDockerfile is <context>/Dockerfile, else the lowercase name
// BuildKit also accepts. Names are compared exactly: BuildKit asks for the
// file by name, and the Mac's file system ignores case.
func defaultDockerfile(ctxDir string) string {
	p := filepath.Join(ctxDir, "Dockerfile")
	entries, err := os.ReadDir(ctxDir)
	if err != nil {
		return p
	}
	lower := false
	for _, e := range entries {
		switch e.Name() {
		case "Dockerfile":
			return p
		case "dockerfile":
			lower = true
		}
	}
	if lower {
		return filepath.Join(ctxDir, "dockerfile")
	}
	return p
}

func frontendAttrs(o Options, filename string) map[string]string {
	attrs := map[string]string{"filename": filename}
	if o.Target != "" {
		attrs["target"] = o.Target
	}
	if o.NoCache {
		attrs["no-cache"] = ""
	}
	if o.Pull {
		attrs["image-resolve-mode"] = "pull"
	}
	if len(o.Platforms) > 0 {
		attrs["platform"] = strings.Join(o.Platforms, ",")
	}
	if o.SBOM {
		attrs["attest:sbom"] = ""
	}
	if o.Provenance != "" {
		attrs["attest:provenance"] = "mode=" + o.Provenance
	}
	for k, v := range o.BuildArgs {
		attrs["build-arg:"+k] = v
	}
	for k, v := range o.Labels {
		attrs["label:"+k] = v
	}
	return attrs
}

// normalizeTags turns -t values into full names (app → docker.io/library/
// app:latest), refusing digests and invalid references as docker does.
func normalizeTags(tags []string) ([]string, error) {
	var out []string
	for _, t := range tags {
		named, err := reference.ParseNormalizedNamed(t)
		if err != nil {
			return nil, fmt.Errorf("invalid tag %q: %w", t, err)
		}
		if _, ok := named.(reference.Digested); ok {
			return nil, fmt.Errorf("invalid tag %q: a tag cannot carry a digest", t)
		}
		out = append(out, reference.TagNameOnly(named).String())
	}
	sort.Strings(out)
	return out, nil
}

// Run builds o on the BuildKit daemon at addr, showing progress on out
// (a terminal gets the tty display in auto mode).
func Run(ctx context.Context, addr string, o Options, out io.Writer) (Result, error) {
	opt, names, err := solveOpt(o)
	if err != nil {
		return Result{}, err
	}
	c, err := client.New(ctx, addr, dialOpts(addr)...)
	if err != nil {
		return Result{}, fmt.Errorf("connect to buildkit at %s: %w", addr, err)
	}
	defer c.Close()
	dockerConfig := config.LoadDefaultConfigFile(io.Discard)
	opt.Session = []session.Attachable{authprovider.NewDockerAuthProvider(authprovider.DockerAuthProviderConfig{
		AuthConfigProvider: authprovider.LoadAuthConfig(dockerConfig),
	})}
	display, err := progressui.NewDisplay(out, displayMode(o.Progress))
	if err != nil {
		return Result{}, fmt.Errorf("progress: %w", err)
	}
	ch := make(chan *client.SolveStatus)
	eg, ctx := errgroup.WithContext(ctx)
	var resp *client.SolveResponse
	eg.Go(func() error {
		var serr error
		resp, serr = c.Solve(ctx, nil, opt, ch)
		return serr
	})
	var warnings []client.VertexWarning
	eg.Go(func() error {
		var derr error
		warnings, derr = display.UpdateFrom(context.WithoutCancel(ctx), ch)
		return derr
	})
	if err := eg.Wait(); err != nil {
		return Result{}, err
	}
	res := Result{ImageID: resp.ExporterResponse["containerimage.digest"], Names: names}
	for _, w := range warnings {
		res.Warnings = append(res.Warnings, string(w.Short))
	}
	return res, nil
}

func displayMode(p string) progressui.DisplayMode {
	switch p {
	case "", "auto":
		return progressui.AutoMode
	}
	return progressui.DisplayMode(p)
}
