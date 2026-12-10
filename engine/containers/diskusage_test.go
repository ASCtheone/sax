package containers

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

func TestContainerAndVolumeDiskUsage(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "used"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "spare"}); err != nil {
		t.Fatal(err)
	}
	up := create(t, m, "up", container.Config{}, container.HostConfig{Binds: []string{"used:/d"}})
	create(t, m, "down", container.Config{}, container.HostConfig{})
	if err := m.StartContainer(ctx, up); err != nil {
		t.Fatal(err)
	}
	du, use, err := m.ContainerDiskUsage(ctx, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if du.TotalCount != 2 || du.ActiveCount != 1 || du.TotalSize != 2000 || du.Reclaimable != 1000 || len(du.Items) != 2 || du.Items[0].SizeRw != 1000 || use["sha256:img"] != 2 {
		t.Fatalf("containers = %+v %v", du, use)
	}
	if du, use, _ := m.ContainerDiskUsage(ctx, false, false); du.Items != nil || du.TotalSize != 0 || use["sha256:img"] != 2 {
		t.Fatalf("counts only = %+v %v", du, use)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := m.ContainerDiskUsage(gone, false, true); err == nil {
		t.Fatal("cancelled df answered")
	}
	vu := m.VolumeDiskUsage(true)
	if vu.TotalCount != 2 || vu.ActiveCount != 1 || len(vu.Items) != 2 || vu.Items[0].UsageData == nil {
		t.Fatalf("volumes = %+v", vu)
	}
	if m.VolumeDiskUsage(false).Items != nil {
		t.Fatal("volume items without verbose")
	}
	if err := m.StopContainer(ctx, up, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestPruneFilters(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	ctx := context.Background()
	keep := create(t, m, "keep", container.Config{Labels: map[string]string{"keep": "yes"}}, container.HostConfig{})
	create(t, m, "drop", container.Config{}, container.HostConfig{})
	r, err := m.PruneContainers(ctx, map[string][]string{"label!": {"keep"}, "until": {strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)}})
	if err != nil || len(r.ContainersDeleted) != 1 || r.ContainersDeleted[0] == keep {
		t.Fatalf("label! prune = %+v %v", r, err)
	}
	if r, err := m.PruneContainers(ctx, map[string][]string{"label": {"keep=no"}}); err != nil || len(r.ContainersDeleted) != 0 {
		t.Fatalf("label prune = %+v %v", r, err)
	}
	// volumes: label! works, until does not exist for them
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "tagged", Labels: map[string]string{"keep": "1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "plain"}); err != nil {
		t.Fatal(err)
	}
	vr, err := m.VolumePrune(ctx, map[string][]string{"all": {"true"}, "label!": {"keep"}})
	if err != nil || len(vr.VolumesDeleted) != 1 || vr.VolumesDeleted[0] != "plain" {
		t.Fatalf("volume prune = %+v %v", vr, err)
	}
	if _, err := m.VolumePrune(ctx, map[string][]string{"until": {"1h"}}); errs.Status(err) != 400 {
		t.Fatalf("volume until = %v", err)
	}
	if _, err := m.NetworkPrune(ctx, map[string][]string{"label!": {"x"}}); err != nil {
		t.Fatalf("network label! = %v", err)
	}
}
