package containers

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// ContainerChanges implements api.ContainerBackend (docker diff).
// The walk can take long, so stop and rm are not held up behind it.
func (m *Manager) ContainerChanges(ctx context.Context, ref string) ([]container.FilesystemChange, error) {
	r, err := m.store.Get(ref)
	if err != nil {
		return nil, err
	}
	cs, err := m.rt.Changes(ctx, r.ID)
	if err != nil {
		return nil, fmt.Errorf("changes of container %s: %w", r.ID, err)
	}
	return cs, nil
}

// CommitContainer implements api.ContainerBackend (docker commit), after
// dockerd's CreateImageFromContainer: --change instructions apply to the
// given config (else the container's), the container's config fills in
// the rest, and a running container is frozen meanwhile unless asked not.
// The op lock covers the checks and the freeze only: as with dockerd, a
// long commit does not hold up stop, kill or rm (which then fail it).
func (m *Manager) CommitContainer(ctx context.Context, o api.CommitOptions) (string, error) {
	name, shown, err := commitRef(o.Repo, o.Tag)
	if err != nil {
		return "", err
	}
	r, unlock, err := m.locked(o.Container)
	if err != nil {
		return "", err
	}
	switch r.State.Status {
	case container.StateDead:
		unlock()
		return "", errs.Conflict(fmt.Sprintf("You cannot commit container %s which is Dead", r.ID))
	case container.StateRemoving:
		unlock()
		return "", errs.Conflict(fmt.Sprintf("You cannot commit container %s which is being removed", r.ID))
	}
	resume := m.freezeForCommit(ctx, r, o.Pause)
	unlock()
	defer resume()
	ctrCfg := m.commitBase(ctx, r)
	user := ctrCfg
	if o.Config != nil {
		user = *o.Config
	}
	applied, err := applyChanges(user, o.Changes)
	if err != nil {
		return "", errs.Invalid(err.Error())
	}
	id, err := m.rt.Commit(ctx, CommitSpec{
		ID: r.ID, ImageID: r.ImageID, ImageName: r.ImageName, Platform: r.Platform, Ref: name,
		Author: o.Author, Comment: o.Comment, CreatedBy: strings.Join(r.Config.Cmd, " "),
		Config: mergeCommitConfig(applied, ctrCfg),
	})
	if err != nil {
		return "", fmt.Errorf("commit container %s: %w", r.ID, err)
	}
	if name != "" {
		m.events.Publish(events.ImageEventType, events.ActionTag, id, map[string]string{"name": shown})
	}
	m.emit(r, events.ActionCommit, map[string]string{"comment": o.Comment, "imageID": id, "imageRef": shown})
	return id, nil
}

// freezeForCommit pauses a running container that is not paused yet;
// the returned func thaws it.
func (m *Manager) freezeForCommit(ctx context.Context, r Record, pause bool) func() {
	if !pause || r.State.Status != container.StateRunning {
		return func() {}
	}
	task := m.liveTask(r.ID)
	if task == nil || task.Pause(ctx) != nil {
		return func() {}
	}
	return func() { _ = task.Resume(context.WithoutCancel(ctx)) }
}

// commitBase is the container's config as dockerd keeps it: with the
// image's volumes, which this engine resolves into mounts instead.
func (m *Manager) commitBase(ctx context.Context, r Record) container.Config {
	cfg := cloneConfig(r.Config)
	img, err := m.rt.ResolveImage(ctx, r.ImageName, r.Platform)
	if err != nil || len(img.Config.Volumes) == 0 {
		return cfg
	}
	if cfg.Volumes == nil {
		cfg.Volumes = map[string]struct{}{}
	}
	maps.Copy(cfg.Volumes, img.Config.Volumes)
	return cfg
}

// commitRef is the normalized repo[:tag] to name the image and its short
// form, "" for none.
func commitRef(repo, tag string) (full, shown string, err error) {
	if repo == "" {
		return "", "", nil
	}
	named, err := reference.ParseNormalizedNamed(repo)
	if err != nil {
		return "", "", errs.Invalid("invalid reference format: " + err.Error())
	}
	if _, ok := named.(reference.Canonical); ok {
		return "", "", errs.Invalid("refusing to create a tag with a digest reference")
	}
	if tag != "" {
		if named, err = reference.WithTag(reference.TrimNamed(named), tag); err != nil {
			return "", "", errs.Invalid("invalid reference format: " + err.Error())
		}
	}
	named = reference.TagNameOnly(named)
	return named.String(), reference.FamiliarString(named), nil
}
