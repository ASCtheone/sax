package containerd

import (
	"context"
	"fmt"
	"io"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/images/archive"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/platforms"
	"github.com/moby/moby/api/types/jsonstream"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/errs"
)

// ExportImages implements api.ImageBackend (docker save). Each image is
// written as its best present platform manifest with a Docker
// manifest.json, so both docker load and sax load read it. Every name is
// resolved before the first byte is written.
func (b *Backend) ExportImages(ctx context.Context, names []string, w io.Writer) error {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	byDigest := map[string]*exportItem{}
	var order []string
	for _, n := range names {
		g, err := b.findImage(ctx, n)
		if err != nil {
			return err
		}
		desc, err := b.exportManifest(ctx, g)
		if err != nil {
			return err
		}
		key := desc.Digest.String()
		it, ok := byDigest[key]
		if !ok {
			it = &exportItem{desc: desc}
			byDigest[key] = it
			order = append(order, key)
		}
		it.names = appendUniqueAll(it.names, exportNames(n, g)...)
	}
	opts := []archive.ExportOpt{}
	for _, k := range order {
		it := byDigest[k]
		opts = append(opts, archive.WithManifest(it.desc, it.names...))
	}
	if err := b.client.Export(ctx, w, opts...); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	return nil
}

type exportItem struct {
	desc  ocispec.Descriptor
	names []string
}

// exportNames are the tags to record: the one asked for, or every tag of
// the image when it was named by ID.
func exportNames(asked string, g imageGroup) []string {
	if full, err := normalizeRef(asked); err == nil && contains(g.Names, full) {
		if isTagged(full) {
			return []string{full}
		}
		return nil
	}
	var out []string
	for _, n := range g.Names {
		if isTagged(n) {
			out = append(out, n)
		}
	}
	return out
}

func (b *Backend) exportManifest(ctx context.Context, g imageGroup) (ocispec.Descriptor, error) {
	if !images.IsIndexType(g.Target.MediaType) {
		return g.Target, nil
	}
	mans := b.manifests(ctx, g.Names[0], g.Target)
	p, ok := bestPlatform(mans)
	if !ok {
		return ocispec.Descriptor{}, errs.Conflict("image " + shortID(g.Target.Digest.String()) + " has no platform content to save")
	}
	for _, m := range mans {
		if m.Available && m.ImageData != nil && platforms.Only(p).Match(m.ImageData.Platform) {
			d := m.Descriptor
			return d, nil
		}
	}
	return ocispec.Descriptor{}, errs.Conflict("image " + shortID(g.Target.Digest.String()) + " has no platform content to save")
}

// LoadImages implements api.ImageBackend (docker load): import a Docker
// or OCI archive, then unpack each image's best present platform.
func (b *Backend) LoadImages(ctx context.Context, r io.Reader, send func(jsonstream.Message)) error {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	imgs, err := b.client.Import(ctx, r, client.WithAllPlatforms(true), client.WithSkipMissing())
	if err != nil {
		return errs.Invalid("load: " + err.Error())
	}
	if len(imgs) == 0 {
		return errs.Invalid("load: the archive holds no images")
	}
	for _, img := range imgs {
		if err := b.unpack(ctx, img); err != nil {
			return err
		}
		if isTagged(img.Name) {
			send(jsonstream.Message{Stream: "Loaded image: " + familiar(img.Name) + "\n"})
			continue
		}
		send(jsonstream.Message{Stream: "Loaded image ID: " + img.Target.Digest.String() + "\n"})
	}
	return nil
}

func (b *Backend) unpack(ctx context.Context, img images.Image) error {
	mans := b.manifests(ctx, img.Name, img.Target)
	p, ok := bestPlatform(mans)
	if !ok {
		return nil // nothing present to unpack (an index without content)
	}
	ci := client.NewImageWithPlatform(b.client, img, platforms.Only(p))
	if err := ci.Unpack(ctx, snapshotter); err != nil {
		return fmt.Errorf("unpack %s: %w", familiar(img.Name), err)
	}
	return nil
}

func appendUniqueAll(s []string, vs ...string) []string {
	for _, v := range vs {
		s = appendUnique(s, v)
	}
	return s
}
