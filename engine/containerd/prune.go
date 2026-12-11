package containerd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/image"

	"github.com/asc/sax/engine/api"
)

// PruneImages implements api.ImageBackend: untagged images, or with All
// every image no container uses.
func (b *Backend) PruneImages(ctx context.Context, o api.PruneOptions) (image.PruneReport, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	imgs, err := b.client.ImageService().List(ctx)
	if err != nil {
		return image.PruneReport{}, fmt.Errorf("list images: %w", err)
	}
	report := image.PruneReport{ImagesDeleted: []image.DeleteResponse{}}
	for _, g := range pruneCandidates(groupImages(imgs), o.All) {
		mans := b.manifests(ctx, g.Names[0], g.Target)
		if !pruneSelects(o, g, b.imageConfig(ctx, g, mans)) || b.checkNotInUse(ctx, g.Names, false) != nil {
			continue
		}
		size := totalSize(mans)
		resp, err := b.deleteGroup(ctx, g)
		if err != nil {
			return report, err
		}
		report.ImagesDeleted = append(report.ImagesDeleted, resp...)
		if size > 0 {
			report.SpaceReclaimed += uint64(size)
		}
	}
	return report, nil
}

// pruneCandidates: dangling images, or all of them. Dangling means no name
// at all, as dockerd and the dangling list filter count it: an untagged
// build, or an image whose tags were all removed. One pulled by digest is
// not dangling.
func pruneCandidates(groups []imageGroup, all bool) []imageGroup {
	var out []imageGroup
	for _, g := range groups {
		if all || len(g.Tags) == 0 && len(g.Digests) == 0 {
			out = append(out, g)
		}
	}
	return out
}

// deleteGroup removes every name of g, the last one synchronously so the
// content is garbage collected before returning.
func (b *Backend) deleteGroup(ctx context.Context, g imageGroup) ([]image.DeleteResponse, error) {
	is := b.client.ImageService()
	var resp []image.DeleteResponse
	for i, n := range g.Names {
		var opts []images.DeleteOpt
		if i == len(g.Names)-1 {
			opts = append(opts, images.SynchronousDelete())
		}
		if err := is.Delete(ctx, n, opts...); err != nil && !errdefs.IsNotFound(err) {
			return resp, fmt.Errorf("delete %s: %w", familiar(n), err)
		}
		if isTagged(n) {
			resp = append(resp, image.DeleteResponse{Untagged: familiar(n)})
		}
	}
	return append(resp, image.DeleteResponse{Deleted: g.Target.Digest.String()}), nil
}

// pruneSelects applies a prune's until, label and label! filters to an
// image: its config's creation time (else the record's) and labels.
func pruneSelects(o api.PruneOptions, g imageGroup, cfg *dockerspec.DockerOCIImage) bool {
	created := time.Unix(g.Created, 0)
	var labels map[string]string
	if cfg != nil {
		if cfg.Created != nil {
			created = *cfg.Created
		}
		labels = cfg.Config.Labels
	}
	if !o.Until.IsZero() && !created.Before(o.Until) {
		return false
	}
	for _, l := range o.Labels {
		if !hasImageLabel(labels, l) {
			return false
		}
	}
	for _, l := range o.NotWith {
		if hasImageLabel(labels, l) {
			return false
		}
	}
	return true
}

func hasImageLabel(labels map[string]string, want string) bool {
	k, v, withValue := strings.Cut(want, "=")
	got, ok := labels[k]
	return ok && (!withValue || got == v)
}
