package containers

import (
	"context"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/api"
)

// ContainerDiskUsage is the containers' part of docker system df: their
// writable layers (measured only with sizes), reclaimable when stopped.
// imageUse counts the containers of each image ID.
func (m *Manager) ContainerDiskUsage(ctx context.Context, items, sizes bool) (du *container.DiskUsage, imageUse map[string]int, err error) {
	list, err := m.ListContainers(ctx, api.ContainerListOptions{All: true})
	if err != nil {
		return nil, nil, err
	}
	du, imageUse = &container.DiskUsage{TotalCount: int64(len(list))}, map[string]int{}
	for i := range list {
		c := &list[i]
		imageUse[c.ImageID]++
		var size int64
		if sizes {
			if n, uerr := m.rt.Usage(ctx, c.ID); uerr == nil { // else being removed, or no snapshot
				size = n
			}
		}
		c.SizeRw = size
		du.TotalSize += size
		if c.State == container.StateRunning || c.State == container.StateRestarting {
			du.ActiveCount++
		} else {
			du.Reclaimable += size
		}
	}
	if items {
		du.Items = list
	}
	if ctx.Err() != nil { // the client went: the sizes are partial
		return nil, nil, ctx.Err()
	}
	return du, imageUse, nil
}

// VolumeDiskUsage is the volumes' part of docker system df: unused ones
// are reclaimable.
// The sizes are measured outside volMu: walking large volumes must not
// hold up creates and removes.
func (m *Manager) VolumeDiskUsage(items bool) *volume.DiskUsage {
	m.volMu.Lock()
	vols := m.vols.List()
	outs := make([]volume.Volume, len(vols))
	for i, v := range vols {
		outs[i] = m.volumeAPI(v, false)
		outs[i].UsageData = &volume.UsageData{RefCount: int64(len(m.volumeUsers(v.Name)))}
	}
	m.volMu.Unlock()
	du := &volume.DiskUsage{TotalCount: int64(len(vols))}
	for _, out := range outs {
		u := out.UsageData
		u.Size = m.vols.Size(out.Name)
		du.TotalSize += u.Size
		if u.RefCount > 0 {
			du.ActiveCount++
		} else {
			du.Reclaimable += u.Size
		}
		if items {
			du.Items = append(du.Items, out)
		}
	}
	return du
}
