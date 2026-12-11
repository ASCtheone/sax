package cmm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// Builder runs one image build: argv are docker build flags and the
// context path, as sax cm build takes them.
type Builder func(ctx context.Context, argv []string) error

// BuildOptions are docker compose build's flags that sax cmm takes.
type BuildOptions struct {
	NoCache  bool
	Pull     bool
	Quiet    bool
	Services []string
}

// Build builds the images of the named services with build: (all when
// none), tagged with their image name and build.tags.
func (r *Runner) Build(ctx context.Context, o BuildOptions) error {
	for _, name := range r.selected(o.Services) {
		s, err := r.Project.GetService(name)
		if err != nil {
			return err
		}
		if s.Build == nil {
			continue
		}
		if err := r.buildService(ctx, s, o); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) buildService(ctx context.Context, s types.ServiceConfig, o BuildOptions) error {
	if r.Builder == nil {
		return fmt.Errorf("service %q: no builder configured", s.Name)
	}
	argv, cleanup, err := buildArgs(r.Project, s, o)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := r.Builder(ctx, argv); err != nil {
		return fmt.Errorf("build %s: %w", s.Name, err)
	}
	r.say("Image", imageName(r.Project, s), "Built")
	return nil
}

// buildArgs is the docker build command line for s; cleanup removes a
// dockerfile_inline's temporary file.
func buildArgs(p *types.Project, s types.ServiceConfig, o BuildOptions) ([]string, func(), error) {
	b := s.Build
	cleanup := func() {}
	if bad := unsupportedBuild(b); len(bad) > 0 {
		return nil, cleanup, fmt.Errorf("services.%s.build: not supported by sax cmm yet: %s", s.Name, strings.Join(bad, ", "))
	}
	if strings.Contains(b.Context, "://") || strings.HasPrefix(b.Context, "git@") {
		return nil, cleanup, fmt.Errorf("services.%s.build.context: remote contexts are not supported by sax cmm yet: %s", s.Name, b.Context)
	}
	ctxDir := b.Context
	if ctxDir == "" {
		ctxDir = "."
	}
	argv := []string{"-t", imageName(p, s)}
	for _, t := range b.Tags {
		argv = append(argv, "-t", t)
	}
	switch {
	case b.DockerfileInline != "":
		f, err := os.CreateTemp("", "sax-cmm-dockerfile-*")
		if err != nil {
			return nil, cleanup, fmt.Errorf("dockerfile_inline: %w", err)
		}
		cleanup = func() { _ = os.Remove(f.Name()) }
		if _, err := f.WriteString(b.DockerfileInline); err != nil {
			f.Close()
			return nil, cleanup, fmt.Errorf("dockerfile_inline: %w", err)
		}
		if err := f.Close(); err != nil {
			return nil, cleanup, fmt.Errorf("dockerfile_inline: %w", err)
		}
		argv = append(argv, "-f", f.Name())
	case b.Dockerfile != "":
		df := b.Dockerfile
		if !filepath.IsAbs(df) {
			df = filepath.Join(ctxDir, df)
		}
		argv = append(argv, "-f", df)
	}
	if b.Target != "" {
		argv = append(argv, "--target", b.Target)
	}
	for _, kv := range environment(b.Args) {
		argv = append(argv, "--build-arg", kv)
	}
	labels := make([]string, 0, len(b.Labels))
	for k, v := range b.Labels {
		labels = append(labels, k+"="+v)
	}
	sort.Strings(labels)
	for _, l := range labels {
		argv = append(argv, "--label", l)
	}
	if b.NoCache || o.NoCache {
		argv = append(argv, "--no-cache")
	}
	if b.Pull || o.Pull {
		argv = append(argv, "--pull")
	}
	if o.Quiet {
		argv = append(argv, "--progress", "quiet")
	}
	return append(argv, ctxDir), cleanup, nil
}

// unsupportedBuild names the build keys the sax build helper lacks.
func unsupportedBuild(b *types.BuildConfig) []string {
	var bad []string
	add := func(cond bool, key string) {
		if cond {
			bad = append(bad, key)
		}
	}
	add(len(b.Secrets) > 0, "secrets")
	add(len(b.SSH) > 0, "ssh")
	add(len(b.AdditionalContexts) > 0, "additional_contexts")
	add(len(b.Platforms) > 1, "platforms (more than one)")
	add(len(b.CacheTo) > 0, "cache_to")
	add(len(b.Entitlements) > 0 || b.Privileged, "entitlements/privileged")
	add(b.Network != "" && b.Network != "default", "network")
	return bad
}
