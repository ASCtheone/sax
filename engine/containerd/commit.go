package containerd

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strconv"
	"time"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/pkg/archive"
	"github.com/containerd/errdefs"
	"github.com/containerd/platforms"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/containers"
)

// emptyTarSize is a tar archive without entries: its two zero blocks.
const emptyTarSize = 1024

// Commit implements containers.Runtime (docker commit): the container's
// changes become a new layer on its image, with s.Config as the image
// config. The image is named s.Ref, or left dangling, and unpacked; its ID
// (the manifest digest) is returned.
func (r runtime) Commit(ctx context.Context, s containers.CommitSpec) (string, error) {
	ctx, done, err := r.leased(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	p, err := platforms.Parse(s.Platform)
	if err != nil {
		return "", fmt.Errorf("platform %q: %w", s.Platform, err)
	}
	parentMan, parentCfg, err := r.parentImage(ctx, s.ImageName, p)
	if err != nil {
		return "", err
	}
	var layer *ocispec.Descriptor
	var diffID digest.Digest
	err = r.withRoots(ctx, s.ID, func(lower, upper string) error {
		layer, diffID, err = r.writeLayer(ctx, s.ID, lower, upper)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("export layer: %w", err)
	}
	cfg := commitImageConfig(parentCfg, p, diffID, s, time.Now().UTC())
	layers := append([]ocispec.Descriptor(nil), parentMan.Layers...)
	if layer != nil {
		layers = append(layers, *layer)
	}
	man, err := r.writeManifest(ctx, cfg, layers)
	if err != nil {
		return "", err
	}
	name := s.Ref
	if name == "" {
		name = danglingRepo + "@" + man.Digest.String()
	}
	img, err := r.putImage(ctx, images.Image{Name: name, Target: man})
	if err != nil {
		return "", err
	}
	if err := client.NewImageWithPlatform(r.b.client, img, platforms.Only(p)).Unpack(ctx, snapshotter); err != nil {
		return "", fmt.Errorf("unpack: %w", err)
	}
	return man.Digest.String(), nil
}

// parentImage reads the manifest and config the container was made from.
// A removed image is an error, as dockerd reports for a missing parent.
func (r runtime) parentImage(ctx context.Context, name string, p ocispec.Platform) (ocispec.Manifest, dockerspec.DockerOCIImage, error) {
	var cfg dockerspec.DockerOCIImage
	rec, err := r.b.client.ImageService().Get(ctx, name)
	if err != nil {
		return ocispec.Manifest{}, cfg, fmt.Errorf("image %s: %w", familiar(name), err)
	}
	cs := r.b.client.ContentStore()
	man, err := images.Manifest(ctx, cs, rec.Target, platforms.Only(p))
	if err != nil {
		return ocispec.Manifest{}, cfg, fmt.Errorf("image %s manifest: %w", familiar(name), err)
	}
	blob, err := content.ReadBlob(ctx, cs, man.Config)
	if err != nil {
		return ocispec.Manifest{}, cfg, fmt.Errorf("image %s config: %w", familiar(name), err)
	}
	if err := json.Unmarshal(blob, &cfg); err != nil {
		return ocispec.Manifest{}, cfg, fmt.Errorf("image %s config: %w", familiar(name), err)
	}
	return man, cfg, nil
}

// writeLayer stores the diff from lower to upper as a gzip layer; nil
// when nothing changed. The returned digest is the uncompressed one.
func (r runtime) writeLayer(ctx context.Context, id, lower, upper string) (*ocispec.Descriptor, digest.Digest, error) {
	cs := r.b.client.ContentStore()
	ref := "sax-commit-" + id + "-" + uniqueSuffix()
	w, err := cs.Writer(ctx, content.WithRef(ref))
	if err != nil {
		return nil, "", fmt.Errorf("content writer: %w", err)
	}
	defer w.Close()
	compressed := &countWriter{w: w}
	gz := gzip.NewWriter(compressed)
	raw := &countWriter{w: gz}
	diffID := digest.Canonical.Digester()
	if err := archive.WriteDiff(ctx, io.MultiWriter(raw, diffID.Hash()), lower, upper); err != nil {
		_ = cs.Abort(context.WithoutCancel(ctx), ref)
		return nil, "", err
	}
	if err := gz.Close(); err != nil {
		_ = cs.Abort(context.WithoutCancel(ctx), ref)
		return nil, "", err
	}
	if raw.n <= emptyTarSize {
		return nil, "", cs.Abort(ctx, ref)
	}
	dgst := w.Digest()
	labels := map[string]string{"containerd.io/uncompressed": diffID.Digest().String()}
	if err := w.Commit(ctx, compressed.n, dgst, content.WithLabels(labels)); err != nil && !errdefs.IsAlreadyExists(err) {
		return nil, "", fmt.Errorf("commit layer: %w", err)
	}
	return &ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: dgst, Size: compressed.n}, diffID.Digest(), nil
}

// writeManifest stores the config and an OCI manifest over layers, with
// the labels that keep them from garbage collection.
func (r runtime) writeManifest(ctx context.Context, cfg dockerspec.DockerOCIImage, layers []ocispec.Descriptor) (ocispec.Descriptor, error) {
	cfgDesc, err := r.writeJSON(ctx, ocispec.MediaTypeImageConfig, cfg, nil)
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("write config: %w", err)
	}
	labels := map[string]string{"containerd.io/gc.ref.content.config": cfgDesc.Digest.String()}
	for i, l := range layers {
		labels["containerd.io/gc.ref.content.l."+strconv.Itoa(i)] = l.Digest.String()
	}
	man := ocispec.Manifest{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageManifest, Config: cfgDesc, Layers: layers}
	desc, err := r.writeJSON(ctx, ocispec.MediaTypeImageManifest, man, labels)
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("write manifest: %w", err)
	}
	return desc, nil
}

func (r runtime) writeJSON(ctx context.Context, mediaType string, v any, labels map[string]string) (ocispec.Descriptor, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	desc := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(b), Size: int64(len(b))}
	ref := "sax-commit-" + desc.Digest.Encoded()
	if err := content.WriteBlob(ctx, r.b.client.ContentStore(), ref, bytes.NewReader(b), desc, content.WithLabels(labels)); err != nil {
		return ocispec.Descriptor{}, err
	}
	return desc, nil
}

// putImage creates the image record, moving the name if it exists.
func (r runtime) putImage(ctx context.Context, img images.Image) (images.Image, error) {
	is := r.b.client.ImageService()
	out, err := is.Create(ctx, img)
	if errdefs.IsAlreadyExists(err) {
		out, err = is.Update(ctx, img, "target")
	}
	if err != nil {
		return images.Image{}, fmt.Errorf("image %s: %w", familiar(img.Name), err)
	}
	return out, nil
}

// commitImageConfig is dockerd's generateCommitImageConfig: the parent's
// config with one more layer and history entry, and s.Config.
func commitImageConfig(base dockerspec.DockerOCIImage, p ocispec.Platform, diffID digest.Digest, s containers.CommitSpec, now time.Time) dockerspec.DockerOCIImage {
	author := s.Author
	if author == "" {
		author = base.Author
	}
	if base.Architecture == "" {
		base.Architecture, base.Variant = p.Architecture, p.Variant
	}
	if base.OS == "" {
		base.OS = p.OS
	}
	diffIDs := append([]digest.Digest(nil), base.RootFS.DiffIDs...)
	if diffID != "" {
		diffIDs = append(diffIDs, diffID)
	}
	history := append([]ocispec.History(nil), base.History...)
	history = append(history, ocispec.History{Created: &now, CreatedBy: s.CreatedBy, Author: author, Comment: s.Comment, EmptyLayer: diffID == ""})
	return dockerspec.DockerOCIImage{
		Image: ocispec.Image{
			Created:  &now,
			Author:   author,
			Platform: ocispec.Platform{Architecture: base.Architecture, OS: base.OS, Variant: base.Variant, OSVersion: base.OSVersion},
			RootFS:   ocispec.RootFS{Type: "layers", DiffIDs: diffIDs},
			History:  history,
		},
		Config: imageConfigOf(s),
	}
}

// imageConfigOf is the image config part of a commit's container config.
func imageConfigOf(s containers.CommitSpec) dockerspec.DockerOCIImageConfig {
	c := s.Config
	exposed := map[string]struct{}{}
	for p := range c.ExposedPorts {
		exposed[p.String()] = struct{}{}
	}
	if len(exposed) == 0 {
		exposed = nil
	}
	out := dockerspec.DockerOCIImageConfig{
		ImageConfig: ocispec.ImageConfig{
			User: c.User, ExposedPorts: exposed, Env: c.Env, Entrypoint: c.Entrypoint, Cmd: c.Cmd,
			Volumes: maps.Clone(c.Volumes), WorkingDir: c.WorkingDir, Labels: maps.Clone(c.Labels),
			StopSignal: c.StopSignal, ArgsEscaped: c.ArgsEscaped, //nolint:staticcheck // Windows-only field, kept as dockerd does
		},
		DockerOCIImageConfigExt: dockerspec.DockerOCIImageConfigExt{OnBuild: c.OnBuild, Shell: c.Shell},
	}
	if h := c.Healthcheck; h != nil {
		out.Healthcheck = &dockerspec.HealthcheckConfig{Test: h.Test, Interval: h.Interval, Timeout: h.Timeout,
			StartPeriod: h.StartPeriod, StartInterval: h.StartInterval, Retries: h.Retries}
	}
	return out
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
