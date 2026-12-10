package api

import (
	"context"
	"net/http"

	"github.com/moby/moby/api/types/build"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/api/types/volume"
)

// DiskUsageOptions is GET /system/df: which objects, and whether to list
// them.
type DiskUsageOptions struct {
	Containers, Images, Volumes, BuildCache bool
	Verbose                                 bool
}

// SystemBackend serves disk usage.
type SystemBackend interface {
	DiskUsage(ctx context.Context, o DiskUsageOptions) (system.DiskUsage, error)
}

// legacyDiskUsage is /system/df before API 1.52: plain lists.
type legacyDiskUsage struct {
	LayersSize int64
	Images     []image.Summary
	Containers []container.Summary
	Volumes    []volume.Volume
	BuildCache []build.CacheRecord
}

// diskUsage is GET /system/df. Before API 1.52 the answer is the legacy
// lists, which carry everything; from 1.52 it is per-type usage with the
// items only when verbose.
func (s *Server) diskUsage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	o := DiskUsageOptions{Verbose: parseBool(q.Get("verbose"))}
	types := q["type"]
	if len(types) == 0 {
		o.Containers, o.Images, o.Volumes, o.BuildCache = true, true, true, true
	}
	for _, t := range types {
		switch system.DiskUsageObject(t) {
		case system.ContainerObject:
			o.Containers = true
		case system.ImageObject:
			o.Images = true
		case system.VolumeObject:
			o.Volumes = true
		case system.BuildCacheObject:
			o.BuildCache = true
		default:
			writeError(w, http.StatusBadRequest, "invalid type: "+t)
			return
		}
	}
	legacy := compareVersions(requestVersion(r), "1.52") < 0
	if legacy {
		o.Verbose = true
	}
	du, err := s.backend.DiskUsage(r.Context(), o)
	if err != nil {
		writeErr(w, err)
		return
	}
	if legacy {
		writeJSON(w, http.StatusOK, toLegacyDiskUsage(du))
		return
	}
	writeJSON(w, http.StatusOK, du)
}

func toLegacyDiskUsage(du system.DiskUsage) legacyDiskUsage {
	out := legacyDiskUsage{Images: []image.Summary{}, Containers: []container.Summary{}, Volumes: []volume.Volume{},
		BuildCache: []build.CacheRecord{}} // lists, never null, for non-Go clients
	if u := du.ImageUsage; u != nil {
		out.LayersSize = u.TotalSize
		out.Images = append(out.Images, u.Items...)
	}
	if u := du.ContainerUsage; u != nil {
		out.Containers = append(out.Containers, u.Items...)
	}
	if u := du.VolumeUsage; u != nil {
		out.Volumes = append(out.Volumes, u.Items...)
	}
	if u := du.BuildCacheUsage; u != nil {
		out.BuildCache = append(out.BuildCache, u.Items...)
	}
	return out
}

// pruneBuildCache is POST /build/prune. The engine keeps no build cache
// (BuildKit runs beside it on the machine), so there is nothing to take;
// docker system prune calls it last.
func (s *Server) pruneBuildCache(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, build.CachePruneReport{CachesDeleted: []string{}})
}

type versionKey struct{}

// requestVersion is the API version in the request's path, else the
// newest.
func requestVersion(r *http.Request) string {
	if v, ok := r.Context().Value(versionKey{}).(string); ok && v != "" {
		return v
	}
	return MaxAPIVersion
}
