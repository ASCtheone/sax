package containerd

import (
	"context"
	"fmt"

	"github.com/moby/go-archive"
	"github.com/moby/moby/api/types/container"
)

// Changes implements containers.Runtime (docker diff): what the container
// added, changed or deleted relative to its image (and init layer).
func (r runtime) Changes(ctx context.Context, id string) ([]container.FilesystemChange, error) {
	ctx, done, err := r.leased(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []container.FilesystemChange
	err = r.withRoots(ctx, id, func(lower, upper string) error {
		cs, err := archive.ChangesDirs(upper, lower)
		if err != nil {
			return fmt.Errorf("compare: %w", err)
		}
		out = toFilesystemChanges(cs)
		return nil
	})
	return out, err
}

// toFilesystemChanges maps go-archive's kinds onto the API's: both use
// 0 modified, 1 added, 2 deleted.
func toFilesystemChanges(cs []archive.Change) []container.FilesystemChange {
	out := make([]container.FilesystemChange, 0, len(cs))
	for _, c := range cs {
		out = append(out, container.FilesystemChange{Path: c.Path, Kind: container.ChangeType(c.Kind)})
	}
	return out
}
