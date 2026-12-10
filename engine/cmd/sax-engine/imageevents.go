package main

import (
	"context"
	"io"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/containerd"
)

// imageBackend is the containerd backend, publishing dockerd's image
// events for what succeeded.
type imageBackend struct {
	*containerd.Backend
	ops imageOps // the wrapped calls; the Backend in the engine
	bus publisher
}

func newImageBackend(b *containerd.Backend, bus publisher) imageBackend {
	return imageBackend{Backend: b, ops: b, bus: bus}
}

// imageOps is what imageBackend wraps.
type imageOps interface {
	PullImage(ctx context.Context, o api.PullOptions, send func(jsonstream.Message)) error
	PushImage(ctx context.Context, o api.PushOptions, send func(jsonstream.Message)) error
	TagImage(ctx context.Context, source, repo, tag string) error
	InspectImage(ctx context.Context, name string) (image.InspectResponse, error)
	RemoveImage(ctx context.Context, name string, force bool) ([]image.DeleteResponse, error)
	PruneImages(ctx context.Context, o api.PruneOptions) (image.PruneReport, error)
	LoadImages(ctx context.Context, r io.Reader, send func(jsonstream.Message)) error
	ExportImages(ctx context.Context, names []string, w io.Writer) error
}

type publisher interface {
	Publish(typ events.Type, action events.Action, id string, attrs map[string]string)
}

func (b imageBackend) publish(action events.Action, id, name string) {
	attrs := map[string]string{}
	if name != "" {
		attrs["name"] = name
	}
	b.bus.Publish(events.ImageEventType, action, id, attrs)
}

// publishBuilt publishes a build's image (docker build through the
// engine's BuildKit): "tag" for each name, or "create" when untagged.
func (b imageBackend) publishBuilt(names []string, id string) {
	if len(names) == 0 {
		b.publish(events.ActionCreate, id, "")
		return
	}
	for _, n := range names {
		if named, err := reference.ParseNormalizedNamed(n); err == nil {
			n = reference.FamiliarString(named)
		}
		b.publish(events.ActionTag, id, n)
	}
}

// PullImage publishes "pull" with the reference pulled.
func (b imageBackend) PullImage(ctx context.Context, o api.PullOptions, send func(jsonstream.Message)) error {
	err := b.ops.PullImage(ctx, o, send)
	if err == nil {
		b.publish(events.ActionPull, o.Ref, o.Ref)
	}
	return err
}

// PushImage publishes "push".
func (b imageBackend) PushImage(ctx context.Context, o api.PushOptions, send func(jsonstream.Message)) error {
	err := b.ops.PushImage(ctx, o, send)
	if err == nil {
		ref := o.Name
		if o.Tag != "" {
			ref += ":" + o.Tag
		}
		b.publish(events.ActionPush, ref, ref)
	}
	return err
}

// TagImage publishes "tag" on the image's ID with the new name.
func (b imageBackend) TagImage(ctx context.Context, source, repo, tag string) error {
	if err := b.ops.TagImage(ctx, source, repo, tag); err != nil {
		return err
	}
	name := repo
	if tag != "" {
		name += ":" + tag
	}
	id := source
	if insp, err := b.ops.InspectImage(ctx, source); err == nil {
		id = insp.ID
	}
	b.publish(events.ActionTag, id, name)
	return nil
}

// RemoveImage publishes "untag" and "delete" as the response lists them.
func (b imageBackend) RemoveImage(ctx context.Context, name string, force bool) ([]image.DeleteResponse, error) {
	id := name
	if insp, err := b.ops.InspectImage(ctx, name); err == nil {
		id = insp.ID
	}
	resp, err := b.ops.RemoveImage(ctx, name, force)
	b.publishDeletes(id, resp)
	return resp, err
}

func (b imageBackend) publishDeletes(id string, resp []image.DeleteResponse) {
	for _, r := range resp {
		switch {
		case r.Untagged != "":
			b.publish(events.ActionUnTag, id, r.Untagged)
		case r.Deleted != "":
			b.publish(events.ActionDelete, r.Deleted, "")
		}
	}
}

// PruneImages publishes the deletions and a "prune" event.
func (b imageBackend) PruneImages(ctx context.Context, o api.PruneOptions) (image.PruneReport, error) {
	rep, err := b.ops.PruneImages(ctx, o)
	if err == nil {
		b.publishDeletes("", rep.ImagesDeleted)
		b.bus.Publish(events.ImageEventType, events.ActionPrune, "", map[string]string{"reclaimed": strconv.FormatUint(rep.SpaceReclaimed, 10)})
	}
	return rep, err
}

// LoadImages publishes "load" for every image the archive brought.
func (b imageBackend) LoadImages(ctx context.Context, r io.Reader, send func(jsonstream.Message)) error {
	var loaded []string
	err := b.ops.LoadImages(ctx, r, func(m jsonstream.Message) {
		if name, ok := strings.CutPrefix(m.Stream, "Loaded image: "); ok {
			loaded = append(loaded, strings.TrimSpace(name))
		}
		send(m)
	})
	for _, name := range loaded {
		b.publish(events.ActionLoad, name, name)
	}
	return err
}

// ExportImages publishes "save" for every image saved.
func (b imageBackend) ExportImages(ctx context.Context, names []string, w io.Writer) error {
	err := b.ops.ExportImages(ctx, names, w)
	if err == nil {
		for _, n := range names {
			b.publish(events.ActionSave, n, n)
		}
	}
	return err
}
