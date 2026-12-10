package containerd

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/remotes"
	"github.com/containerd/containerd/v2/core/remotes/docker"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/platforms"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// PushImage implements api.ImageBackend. An empty tag pushes every tag of
// the repository, like dockerd.
func (b *Backend) PushImage(ctx context.Context, o api.PushOptions, send func(jsonstream.Message)) error {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	repo, err := reference.ParseNormalizedNamed(o.Name)
	if err != nil {
		return errs.Invalid("invalid reference format: " + o.Name)
	}
	refs, err := b.pushRefs(ctx, repo, o.Tag)
	if err != nil {
		return err
	}
	send(jsonstream.Message{Status: "The push refers to repository [" + repo.Name() + "]"})
	for _, img := range refs {
		if err := b.pushOne(ctx, img, o, send); err != nil {
			return err
		}
	}
	return nil
}

// pushRefs lists the image records to push.
func (b *Backend) pushRefs(ctx context.Context, repo reference.Named, tag string) ([]images.Image, error) {
	is := b.client.ImageService()
	if tag != "" {
		ref, err := reference.WithTag(repo, tag)
		if err != nil {
			return nil, errs.Invalid("invalid tag: " + tag)
		}
		img, err := is.Get(ctx, ref.String())
		if err != nil {
			return nil, errs.NotFound("An image does not exist locally with the tag: " + reference.FamiliarString(ref))
		}
		return []images.Image{img}, nil
	}
	list, err := is.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	all := tagsOf(list, repo.Name())
	if len(all) == 0 {
		return nil, errs.NotFound("An image does not exist locally with the tag: " + reference.FamiliarName(repo))
	}
	return all, nil
}

// pushOne pushes the whole index when every platform is present, else the
// best present platform's manifest (dockerd does the same).
func (b *Backend) pushOne(ctx context.Context, img images.Image, o api.PushOptions, send func(jsonstream.Message)) error {
	desc := b.pushTarget(ctx, img)
	tracker := docker.NewInMemoryTracker()
	prog := newPushProgress(send)
	wrapper := func(h images.Handler) images.Handler {
		return images.HandlerFunc(func(ctx context.Context, d ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			if images.IsLayerType(d.MediaType) {
				prog.layer(d, remotes.MakeRefKey(ctx, d))
			}
			return h.Handle(ctx, d)
		})
	}
	stop := pollPush(prog, tracker)
	err := b.client.Push(ctx, img.Name, desc,
		client.WithResolver(newResolverWith(ctx, o.Auth, tracker)),
		client.WithImageHandlerWrapper(wrapper),
		client.WithPlatformMatcher(platforms.All),
	)
	stop()
	if err != nil {
		return pushError(img.Name, err)
	}
	prog.finish()
	tag := tagOrDigest(img.Name)
	send(jsonstream.Message{Status: fmt.Sprintf("%s: digest: %s size: %d", tag, desc.Digest, desc.Size)})
	aux, _ := json.Marshal(map[string]any{"Tag": tag, "Digest": desc.Digest.String(), "Size": desc.Size})
	raw := json.RawMessage(aux)
	send(jsonstream.Message{Aux: &raw})
	return nil
}

func (b *Backend) pushTarget(ctx context.Context, img images.Image) ocispec.Descriptor {
	mans := b.manifests(ctx, img.Name, img.Target)
	if !images.IsIndexType(img.Target.MediaType) || allAvailable(mans) {
		return img.Target
	}
	p, ok := bestPlatform(mans)
	if !ok {
		return img.Target // fails with a clear missing-content error
	}
	for _, m := range mans {
		if m.Available && m.ImageData != nil && platforms.Only(p).Match(m.ImageData.Platform) {
			return m.Descriptor
		}
	}
	return img.Target
}

// tagsOf keeps the tagged records of repo (docker.io/library/alpine).
func tagsOf(list []images.Image, repo string) []images.Image {
	var out []images.Image
	for _, img := range list {
		named, err := reference.ParseNormalizedNamed(img.Name)
		if err != nil || named.Name() != repo {
			continue
		}
		if _, ok := named.(reference.Tagged); ok {
			out = append(out, img)
		}
	}
	return out
}

func allAvailable(ms []image.ManifestSummary) bool {
	for _, m := range ms {
		if !m.Available {
			return false
		}
	}
	return len(ms) > 0
}

func pushError(name string, err error) error {
	if isUnauthorized(err) {
		return errs.Unauthorized(fmt.Sprintf("denied: requested access to the resource is denied (%s): %v", familiar(name), err))
	}
	return fmt.Errorf("push %s: %w", familiar(name), err)
}

// pollPush feeds tracker states to prog until stop is called.
func pollPush(prog *pushProgress, tracker docker.StatusTracker) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(progressInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				prog.update(tracker)
				return
			case <-t.C:
				prog.update(tracker)
			}
		}
	}()
	return func() { close(done); wg.Wait() }
}
