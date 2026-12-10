package containerd

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/remotes"
	"github.com/containerd/containerd/v2/core/remotes/docker"
	"github.com/containerd/containerd/v2/core/remotes/docker/config"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"
	"github.com/containerd/platforms"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/registry"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

const (
	snapshotter      = "overlayfs"
	progressInterval = 100 * time.Millisecond
)

// PullImage implements api.ImageBackend: fetch, unpack, and report progress
// the way dockerd does.
func (b *Backend) PullImage(ctx context.Context, o api.PullOptions, send func(jsonstream.Message)) error {
	name, err := normalizeRef(o.Ref)
	if err != nil {
		return err
	}
	platform := platforms.DefaultSpec()
	if o.Platform != "" {
		if platform, err = platforms.Parse(o.Platform); err != nil {
			return errs.Invalid(fmt.Sprintf("invalid platform %q: %v", o.Platform, err))
		}
	}
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	before, _ := b.client.ImageService().Get(ctx, name)

	send(jsonstream.Message{Status: "Pulling from " + repoPath(name), ID: tagOrDigest(name)})
	prog := newPullProgress(send)
	existing := &existingLayers{seen: map[string]bool{}}
	cs := b.client.ContentStore()
	handler := images.HandlerFunc(func(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if images.IsLayerType(desc.MediaType) {
			if _, err := cs.Info(ctx, desc.Digest); err == nil {
				existing.add(shortID(desc.Digest.String()))
			}
			prog.layer(desc)
		}
		return nil, nil
	})
	stop := watchDownloads(ctx, b, prog)
	img, err := b.client.Pull(ctx, name,
		client.WithPullUnpack,
		client.WithPullSnapshotter(snapshotter),
		client.WithPlatform(platforms.Format(platform)),
		client.WithResolver(newResolver(ctx, o.Auth)),
		client.WithImageHandler(handler),
	)
	stop()
	if err != nil {
		return pullError(name, err)
	}
	prog.finish(existing.snapshot())
	send(jsonstream.Message{Status: "Digest: " + img.Target().Digest.String()})
	status := "Downloaded newer image for "
	if before.Target.Digest == img.Target().Digest {
		status = "Image is up to date for "
	}
	send(jsonstream.Message{Status: "Status: " + status + familiar(name)})
	return nil
}

// watchDownloads polls containerd's active ingests until stop is called.
func watchDownloads(ctx context.Context, b *Backend, prog *pullProgress) (stop func()) {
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
				return
			case <-t.C:
				if sts, err := b.client.ContentStore().ListStatuses(ctx); err == nil {
					prog.update(sts)
				}
			}
		}
	}()
	return func() { close(done); wg.Wait() }
}

type existingLayers struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (e *existingLayers) add(id string) { e.mu.Lock(); e.seen[id] = true; e.mu.Unlock() }

func (e *existingLayers) snapshot() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]bool, len(e.seen))
	for k, v := range e.seen {
		out[k] = v
	}
	return out
}

// pullError phrases registry failures like dockerd.
func pullError(name string, err error) error {
	if errdefs.IsNotFound(err) {
		return errs.NotFound(fmt.Sprintf("manifest for %s not found: manifest unknown: %v", familiar(name), err))
	}
	return fmt.Errorf("pull %s: %w", familiar(name), err)
}

// repoPath is the repository path dockerd names in "Pulling from"
// (library/alpine, o/r).
func repoPath(name string) string {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return name
	}
	return reference.Path(named)
}

// tagOrDigest is what dockerd shows as the id of the first pull line.
func tagOrDigest(name string) string {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return ""
	}
	if t, ok := named.(reference.Tagged); ok {
		return t.Tag()
	}
	if d, ok := named.(reference.Digested); ok {
		return d.Digest().String()
	}
	return ""
}

// newResolver resolves registries with the client's credentials, if any.
func newResolver(ctx context.Context, auth *registry.AuthConfig) remotes.Resolver {
	opts := config.HostOptions{}
	if auth != nil {
		user, secret := credentials(auth)
		opts.Credentials = func(string) (string, string, error) { return user, secret, nil }
	}
	return docker.NewResolver(docker.ResolverOptions{Hosts: config.ConfigureHosts(ctx, opts)})
}

// credentials picks the identity token, else username/password, else the
// base64 "user:pass" auth field.
func credentials(a *registry.AuthConfig) (user, secret string) {
	if a.IdentityToken != "" {
		return "", a.IdentityToken
	}
	if a.Username != "" || a.Password != "" {
		return a.Username, a.Password
	}
	if raw, err := base64.StdEncoding.DecodeString(a.Auth); err == nil {
		u, p, _ := strings.Cut(string(raw), ":")
		return u, p
	}
	return "", ""
}
