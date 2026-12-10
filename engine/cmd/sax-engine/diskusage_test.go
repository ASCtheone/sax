package main

import (
	"context"
	"errors"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/api"
)

type fakeImageUsage struct{ listErr, sizeErr, sharedErr error }

func (f fakeImageUsage) ListImages(context.Context, api.ListOptions) ([]image.Summary, error) {
	return []image.Summary{{ID: "sha256:used", Size: 300}, {ID: "sha256:free", Size: 200}}, f.listErr
}
func (f fakeImageUsage) LayersSize(context.Context) (int64, error) { return 450, f.sizeErr }
func (f fakeImageUsage) SharedSizes(context.Context) (map[string]int64, error) {
	return map[string]int64{"sha256:used": 50, "sha256:free": 50}, f.sharedErr
}

type fakeObjects struct{ err error }

func (f fakeObjects) ContainerDiskUsage(_ context.Context, items, _ bool) (*container.DiskUsage, map[string]int, error) {
	du := &container.DiskUsage{TotalCount: 2, ActiveCount: 1, TotalSize: 30, Reclaimable: 10}
	if items {
		du.Items = []container.Summary{{ID: "c1", ImageID: "sha256:used", SizeRw: 20}, {ID: "c2", ImageID: "sha256:used", SizeRw: 10}}
	}
	return du, map[string]int{"sha256:used": 2}, f.err
}
func (fakeObjects) VolumeDiskUsage(bool) *volume.DiskUsage { return &volume.DiskUsage{TotalCount: 3} }

func TestDiskUsageJoin(t *testing.T) {
	ctx := context.Background()
	all := api.DiskUsageOptions{Containers: true, Images: true, Volumes: true, BuildCache: true, Verbose: true}
	du, err := diskUsage(ctx, fakeImageUsage{}, fakeObjects{}, all)
	if err != nil {
		t.Fatal(err)
	}
	iu := du.ImageUsage
	if iu.TotalCount != 2 || iu.ActiveCount != 1 || iu.TotalSize != 450 || iu.Reclaimable != 150 || iu.Items[0].Containers != 2 || iu.Items[1].Containers != 0 || iu.Items[1].SharedSize != 50 {
		t.Fatalf("images = %+v", iu)
	}
	if c := du.ContainerUsage.Items[0]; c.SizeRootFs != 320 {
		t.Fatalf("rootfs = %d", c.SizeRootFs)
	}
	if du.VolumeUsage.TotalCount != 3 || du.BuildCacheUsage == nil {
		t.Fatalf("volumes/build = %+v %+v", du.VolumeUsage, du.BuildCacheUsage)
	}
	// only volumes: no image or container work, nothing else answered
	du, err = diskUsage(ctx, fakeImageUsage{listErr: errors.New("unused")}, fakeObjects{err: errors.New("unused")}, api.DiskUsageOptions{Volumes: true})
	if err != nil || du.ImageUsage != nil || du.ContainerUsage != nil || du.VolumeUsage == nil {
		t.Fatalf("volumes only = %+v %v", du, err)
	}
	// reclaimable never exceeds what images take
	du, _ = diskUsage(ctx, fakeImageUsage{}, fakeObjects{}, api.DiskUsageOptions{Images: true})
	if du.ImageUsage.Items != nil {
		t.Fatal("items without verbose")
	}
	for _, bad := range []struct {
		imgs fakeImageUsage
		objs fakeObjects
	}{
		{fakeImageUsage{}, fakeObjects{err: errors.New("x")}},
		{fakeImageUsage{listErr: errors.New("x")}, fakeObjects{}},
		{fakeImageUsage{sizeErr: errors.New("x")}, fakeObjects{}},
		{fakeImageUsage{sharedErr: errors.New("x")}, fakeObjects{}},
	} {
		if _, err := diskUsage(ctx, bad.imgs, bad.objs, all); err == nil {
			t.Fatalf("error lost: %+v", bad)
		}
	}
}
