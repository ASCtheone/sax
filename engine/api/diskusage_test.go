package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/build"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/errs"
)

type fakeSystem struct {
	got DiskUsageOptions
	err error
}

func (f *fakeSystem) DiskUsage(_ context.Context, o DiskUsageOptions) (system.DiskUsage, error) {
	f.got = o
	du := system.DiskUsage{}
	if o.Images {
		du.ImageUsage = &image.DiskUsage{TotalCount: 2, TotalSize: 500}
		if o.Verbose {
			du.ImageUsage.Items = []image.Summary{{ID: "sha256:a"}}
		}
	}
	if o.Containers {
		du.ContainerUsage = &container.DiskUsage{TotalCount: 1, TotalSize: 7}
		if o.Verbose {
			du.ContainerUsage.Items = []container.Summary{{ID: "c1"}}
		}
	}
	if o.Volumes {
		du.VolumeUsage = &volume.DiskUsage{TotalCount: 1}
		if o.Verbose {
			du.VolumeUsage.Items = []volume.Volume{{Name: "v"}}
		}
	}
	if o.BuildCache {
		du.BuildCacheUsage = &build.DiskUsage{}
	}
	return du, f.err
}

func TestDiskUsage(t *testing.T) {
	fs := &fakeSystem{}
	s := newTestServer(fakeBackend{fakeImages: &fakeImages{}, fakeContainers: &fakeContainers{}, fakeNetworks: &fakeNetworks{}, fakeSystem: fs})

	rec := do(t, s, http.MethodGet, "/v1.56/system/df?type=image&type=volume")
	var du system.DiskUsage
	if err := json.Unmarshal(rec.Body.Bytes(), &du); err != nil || rec.Code != 200 {
		t.Fatalf("df = %d %s", rec.Code, rec.Body)
	}
	if du.ImageUsage == nil || du.ImageUsage.TotalSize != 500 || du.ContainerUsage != nil || du.VolumeUsage == nil || fs.got.Verbose {
		t.Fatalf("typed df = %+v %+v", du, fs.got)
	}
	do(t, s, http.MethodGet, "/system/df?verbose=1")
	if !fs.got.Images || !fs.got.Containers || !fs.got.Volumes || !fs.got.BuildCache || !fs.got.Verbose {
		t.Fatalf("all types = %+v", fs.got)
	}
	// before 1.52: the legacy lists, always with the items
	rec = do(t, s, http.MethodGet, "/v1.47/system/df")
	var legacy legacyDiskUsage
	if err := json.Unmarshal(rec.Body.Bytes(), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.LayersSize != 500 || len(legacy.Images) != 1 || len(legacy.Containers) != 1 || len(legacy.Volumes) != 1 || !fs.got.Verbose {
		t.Fatalf("legacy = %s", rec.Body)
	}
	// legacy lists are never null, even for types not asked for
	rec = do(t, s, http.MethodGet, "/v1.47/system/df?type=image")
	if body := rec.Body.String(); !strings.Contains(body, `"Volumes":[]`) || !strings.Contains(body, `"BuildCache":[]`) {
		t.Fatalf("legacy empty lists = %s", body)
	}
	if rec := do(t, s, http.MethodGet, "/system/df?type=bogus"); rec.Code != 400 {
		t.Fatalf("bad type = %d", rec.Code)
	}
	fs.err = errs.Invalid("nope")
	if rec := do(t, s, http.MethodGet, "/system/df"); rec.Code != 400 {
		t.Fatalf("backend error = %d", rec.Code)
	}
	rec = do(t, s, http.MethodPost, "/v1.56/build/prune?all=1")
	var rep build.CachePruneReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil || rec.Code != 200 || rep.CachesDeleted == nil {
		t.Fatalf("build prune = %d %s", rec.Code, rec.Body)
	}
}
