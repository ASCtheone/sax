package main

import (
	"context"

	"github.com/moby/moby/api/types/build"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/api"
)

// imageUsage is what disk usage needs from the image store.
type imageUsage interface {
	ListImages(ctx context.Context, o api.ListOptions) ([]image.Summary, error)
	LayersSize(ctx context.Context) (int64, error)
	SharedSizes(ctx context.Context) (map[string]int64, error)
}

// objectUsage is what disk usage needs from the container manager.
type objectUsage interface {
	ContainerDiskUsage(ctx context.Context, items, sizes bool) (*container.DiskUsage, map[string]int, error)
	VolumeDiskUsage(items bool) *volume.DiskUsage
}

// DiskUsage implements api.SystemBackend.
func (e engine) DiskUsage(ctx context.Context, o api.DiskUsageOptions) (system.DiskUsage, error) {
	return diskUsage(ctx, e.imageBackend.Backend, e.Manager, o)
}

// diskUsage is docker system df. Images in use by a container are
// active; the rest, stopped containers' layers and unused volumes are
// reclaimable. The engine keeps no build cache (BuildKit runs beside it).
func diskUsage(ctx context.Context, imgs imageUsage, objs objectUsage, o api.DiskUsageOptions) (system.DiskUsage, error) {
	var du system.DiskUsage
	var ctrs *container.DiskUsage
	var imageUse map[string]int
	if o.Containers || o.Images { // images need only the counts
		var err error
		if ctrs, imageUse, err = objs.ContainerDiskUsage(ctx, o.Verbose && o.Containers, o.Containers); err != nil {
			return du, err
		}
	}
	if o.Images || (o.Containers && o.Verbose) { // verbose containers show SizeRootFs
		list, err := imgs.ListImages(ctx, api.ListOptions{})
		if err != nil {
			return du, err
		}
		if o.Images {
			if du.ImageUsage, err = imageDiskUsage(ctx, imgs, list, imageUse, o.Verbose); err != nil {
				return du, err
			}
		}
		withRootFs(ctrs, list)
	}
	if o.Containers {
		du.ContainerUsage = ctrs
	}
	if o.Volumes {
		du.VolumeUsage = objs.VolumeDiskUsage(o.Verbose)
	}
	if o.BuildCache {
		du.BuildCacheUsage = &build.DiskUsage{}
	}
	return du, nil
}

func imageDiskUsage(ctx context.Context, imgs imageUsage, list []image.Summary, imageUse map[string]int, items bool) (*image.DiskUsage, error) {
	total, err := imgs.LayersSize(ctx)
	if err != nil {
		return nil, err
	}
	shared, err := imgs.SharedSizes(ctx)
	if err != nil {
		return nil, err
	}
	du := &image.DiskUsage{TotalCount: int64(len(list)), TotalSize: total}
	var unused int64
	for i := range list {
		n := imageUse[list[i].ID]
		list[i].Containers, list[i].SharedSize = int64(n), min(shared[list[i].ID], list[i].Size)
		if n > 0 {
			du.ActiveCount++
		} else { // what removing it alone frees, as the CLI computes it
			unused += list[i].Size - list[i].SharedSize
		}
	}
	du.Reclaimable = min(unused, total)
	if items {
		du.Items = list
	}
	return du, nil
}

// withRootFs fills each container's SizeRootFs: its layer and its image.
func withRootFs(ctrs *container.DiskUsage, list []image.Summary) {
	if ctrs == nil {
		return
	}
	size := make(map[string]int64, len(list))
	for _, img := range list {
		size[img.ID] = img.Size
	}
	for i := range ctrs.Items {
		c := &ctrs.Items[i]
		c.SizeRootFs = c.SizeRw + size[c.ImageID]
	}
}
