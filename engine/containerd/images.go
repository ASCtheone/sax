package containerd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"
	"github.com/containerd/platforms"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/image"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// ListImages implements api.ImageBackend.
func (b *Backend) ListImages(ctx context.Context, _ api.ListOptions) ([]image.Summary, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	imgs, err := b.client.ImageService().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	out := []image.Summary{}
	for _, g := range groupImages(imgs) {
		mans := b.manifests(ctx, g.Names[0], g.Target)
		cfg := b.imageConfig(ctx, g, mans)
		size := totalSize(mans)
		created := g.Created
		if cfg != nil && cfg.Created != nil {
			created = cfg.Created.Unix()
		}
		s := image.Summary{
			ID: g.Target.Digest.String(), RepoTags: nonNil(g.Tags), RepoDigests: nonNil(g.Digests),
			Created: created, Size: size, Containers: -1, SharedSize: -1, Labels: map[string]string{},
		}
		target := g.Target
		s.Descriptor = &target
		s.Manifests = mans
		if cfg != nil && cfg.Config.Labels != nil {
			s.Labels = cfg.Config.Labels
		}
		out = append(out, s)
	}
	return out, nil
}

// imageConfig reads the image config of the best available platform; nil
// when no platform's content is present.
func (b *Backend) imageConfig(ctx context.Context, g imageGroup, mans []image.ManifestSummary) *dockerspec.DockerOCIImage {
	p, ok := bestPlatform(mans)
	if !ok {
		return nil
	}
	return b.configFor(ctx, g, p)
}

// configFor reads g's image config for platform p; nil if not present.
func (b *Backend) configFor(ctx context.Context, g imageGroup, p ocispec.Platform) *dockerspec.DockerOCIImage {
	img := client.NewImageWithPlatform(b.client, images.Image{Name: g.Names[0], Target: g.Target}, platforms.Only(p))
	desc, err := img.Config(ctx)
	if err != nil {
		return nil
	}
	raw, err := content.ReadBlob(ctx, b.client.ContentStore(), desc)
	if err != nil {
		return nil
	}
	var cfg dockerspec.DockerOCIImage
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil
	}
	return &cfg
}

// InspectImage implements api.ImageBackend.
func (b *Backend) InspectImage(ctx context.Context, name string) (image.InspectResponse, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	g, err := b.findImage(ctx, name)
	if err != nil {
		return image.InspectResponse{}, err
	}
	mans := b.manifests(ctx, g.Names[0], g.Target)
	cfg := b.imageConfig(ctx, g, mans)
	target := g.Target
	resp := image.InspectResponse{
		ID: g.Target.Digest.String(), RepoTags: nonNil(g.Tags), RepoDigests: nonNil(g.Digests),
		Size: totalSize(mans), Descriptor: &target, RootFS: image.RootFS{Type: "layers"}, Manifests: mans,
	}
	if cfg == nil {
		return resp, nil
	}
	if cfg.Created != nil {
		resp.Created = cfg.Created.Format(time.RFC3339Nano)
	}
	resp.Author, resp.Architecture, resp.Variant = cfg.Author, cfg.Architecture, cfg.Variant
	resp.Os, resp.OsVersion = cfg.OS, cfg.OSVersion
	if n := len(cfg.History); n > 0 { // dockerd: the last step's comment (docker commit -m)
		resp.Comment = cfg.History[n-1].Comment
	}
	conf := cfg.Config
	resp.Config = &conf
	for _, d := range cfg.RootFS.DiffIDs {
		resp.RootFS.Layers = append(resp.RootFS.Layers, d.String())
	}
	return resp, nil
}

// findImage resolves a name (alpine, alpine:3.22, ghcr.io/o/r@sha256:...)
// or an image ID / unique ID prefix to its group.
func (b *Backend) findImage(ctx context.Context, name string) (imageGroup, error) {
	imgs, err := b.client.ImageService().List(ctx)
	if err != nil {
		return imageGroup{}, fmt.Errorf("list images: %w", err)
	}
	groups := groupImages(imgs)
	if full, err := normalizeRef(name); err == nil {
		for _, g := range groups {
			for _, n := range g.Names {
				if n == full {
					return g, nil
				}
			}
		}
	}
	if hex := idPrefix(name); hex != "" {
		var match []imageGroup
		for _, g := range groups {
			if strings.HasPrefix(strings.TrimPrefix(g.Target.Digest.String(), "sha256:"), hex) {
				match = append(match, g)
			}
		}
		if len(match) == 1 {
			return match[0], nil
		}
	}
	return imageGroup{}, errs.NotFound("No such image: " + name)
}

// RemoveImage implements api.ImageBackend with dockerd's rules: a name is
// untagged; an ID removes every name (forced if there are several); the
// image is deleted once no name points at it.
func (b *Backend) RemoveImage(ctx context.Context, name string, force bool) ([]image.DeleteResponse, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	g, err := b.findImage(ctx, name)
	if err != nil {
		return nil, err
	}
	full, _ := normalizeRef(name)
	targets, err := removeTargets(g.Names, full, force)
	if err != nil {
		return nil, errs.Conflict(fmt.Sprintf("conflict: unable to delete %s (must be forced) - %v", shortID(g.Target.Digest.String()), err))
	}
	if err := b.checkNotInUse(ctx, targets, force); err != nil {
		return nil, err
	}
	var resp []image.DeleteResponse
	is := b.client.ImageService()
	for i, n := range targets {
		var opts []images.DeleteOpt
		if i == len(targets)-1 && len(targets) == len(g.Names) {
			opts = append(opts, images.SynchronousDelete())
		}
		if err := is.Delete(ctx, n, opts...); err != nil && !errdefs.IsNotFound(err) {
			return resp, fmt.Errorf("delete %s: %w", familiar(n), err)
		}
		if !strings.Contains(n, "@") {
			resp = append(resp, image.DeleteResponse{Untagged: familiar(n)})
		}
	}
	if len(targets) == len(g.Names) {
		resp = append(resp, image.DeleteResponse{Deleted: g.Target.Digest.String()})
	}
	return resp, nil
}

func (b *Backend) checkNotInUse(ctx context.Context, names []string, force bool) error {
	if force {
		return nil
	}
	for _, n := range names {
		cs, err := b.client.Containers(ctx, fmt.Sprintf("image==%s", n))
		if err != nil {
			return fmt.Errorf("list containers: %w", err)
		}
		if len(cs) > 0 {
			shown := n
			if isDangling(n) { // name what was asked for, not the build's internal name
				shown = preferredName(names)
			}
			return errs.Conflict(fmt.Sprintf("conflict: unable to remove repository reference %q (must force) - container %s is using its referenced image", familiar(shown), shortID(cs[0].ID())))
		}
	}
	return nil
}

// TagImage implements api.ImageBackend: repo[:tag] points at source's target.
func (b *Backend) TagImage(ctx context.Context, source, repo, tag string) error {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	g, err := b.findImage(ctx, source)
	if err != nil {
		return err
	}
	ref := repo
	if tag != "" {
		ref = repo + ":" + tag
	}
	name, err := normalizeRef(ref)
	if err != nil {
		return err
	}
	is := b.client.ImageService()
	img := images.Image{Name: name, Target: g.Target}
	if _, err := is.Create(ctx, img); err != nil {
		if !errdefs.IsAlreadyExists(err) {
			return fmt.Errorf("tag %s: %w", familiar(name), err)
		}
		if _, err := is.Update(ctx, img, "target"); err != nil {
			return fmt.Errorf("retag %s: %w", familiar(name), err)
		}
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
