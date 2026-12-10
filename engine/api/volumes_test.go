package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/errs"
)

type fakeVolumes struct {
	created volume.CreateRequest
	filters map[string][]string
	removed string
	force   bool
}

func (f *fakeVolumes) VolumeList(_ context.Context, filters map[string][]string) (volume.ListResponse, error) {
	f.filters = filters
	return volume.ListResponse{Volumes: []volume.Volume{{Name: "data", Driver: "local"}}, Warnings: []string{}}, nil
}
func (f *fakeVolumes) VolumeInspect(_ context.Context, name string) (volume.Volume, error) {
	if name != "data" {
		return volume.Volume{}, errs.NotFound("get " + name + ": no such volume")
	}
	return volume.Volume{Name: "data", Driver: "local"}, nil
}
func (f *fakeVolumes) VolumeCreate(_ context.Context, req volume.CreateRequest) (volume.Volume, error) {
	f.created = req
	return volume.Volume{Name: req.Name, Driver: "local"}, nil
}
func (f *fakeVolumes) VolumeRemove(_ context.Context, name string, force bool) error {
	f.removed, f.force = name, force
	if name == "busy" {
		return errs.Conflict("remove busy: volume is in use - [abc]")
	}
	return nil
}
func (f *fakeVolumes) VolumePrune(_ context.Context, filters map[string][]string) (volume.PruneReport, error) {
	f.filters = filters
	return volume.PruneReport{VolumesDeleted: []string{"x"}, SpaceReclaimed: 5}, nil
}

func TestVolumeRoutes(t *testing.T) {
	fv := &fakeVolumes{}
	s := newTestServer(fakeBackend{fakeImages: &fakeImages{}, fakeContainers: &fakeContainers{}, fakeNetworks: &fakeNetworks{}, fakeVolumes: fv})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("GET", `/v1.57/volumes?filters={"dangling":{"true":true}}`, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Name":"data"`) || fv.filters["dangling"][0] != "true" {
		t.Fatalf("list = %d %s %v", rec.Code, rec.Body, fv.filters)
	}
	if rec := call("GET", `/volumes?filters=nope`, ""); rec.Code != 400 {
		t.Fatalf("bad filters = %d", rec.Code)
	}
	if rec := call("POST", "/volumes/create", `{"Name":"v1","Labels":{"a":"b"}}`); rec.Code != 201 || fv.created.Labels["a"] != "b" {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", "/volumes/create", `{`); rec.Code != 400 {
		t.Fatalf("bad body = %d", rec.Code)
	}
	if rec := call("GET", "/volumes/data", ""); rec.Code != 200 {
		t.Fatalf("inspect = %d", rec.Code)
	}
	if rec := call("GET", "/volumes/ghost", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such volume") {
		t.Fatalf("inspect missing = %d %s", rec.Code, rec.Body)
	}
	if rec := call("DELETE", "/volumes/data?force=1", ""); rec.Code != 204 || fv.removed != "data" || !fv.force {
		t.Fatalf("rm = %d %+v", rec.Code, fv)
	}
	if rec := call("DELETE", "/volumes/busy", ""); rec.Code != 409 {
		t.Fatalf("rm busy = %d", rec.Code)
	}
	if rec := call("POST", `/volumes/prune?filters={"all":{"true":true}}`, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"SpaceReclaimed":5`) {
		t.Fatalf("prune = %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", "/volumes/data/x", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown = %d", rec.Code)
	}
}
