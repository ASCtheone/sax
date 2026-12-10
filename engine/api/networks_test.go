package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
)

type fakeNetworks struct {
	created     network.CreateRequest
	connected   network.ConnectRequest
	disconn     network.DisconnectRequest
	removed     string
	listFilters map[string][]string
}

func (f *fakeNetworks) NetworkList(_ context.Context, fl map[string][]string) ([]network.Summary, error) {
	f.listFilters = fl
	return []network.Summary{{Network: network.Network{Name: "bridge", ID: "b1"}}}, nil
}

func (f *fakeNetworks) NetworkInspect(_ context.Context, ref string) (network.Inspect, error) {
	if ref != "app" {
		return network.Inspect{}, errs.NotFound("network " + ref + " not found")
	}
	return network.Inspect{Network: network.Network{Name: "app", ID: "a1"}, Containers: map[string]network.EndpointResource{}}, nil
}

func (f *fakeNetworks) NetworkCreate(_ context.Context, req network.CreateRequest) (network.CreateResponse, error) {
	if req.Name == "dup" {
		return network.CreateResponse{}, errs.Conflict("network with name dup already exists")
	}
	f.created = req
	return network.CreateResponse{ID: "n1"}, nil
}

func (f *fakeNetworks) NetworkRemove(_ context.Context, ref string) error {
	if ref == "bridge" {
		return errs.Forbidden("bridge is a pre-defined network and cannot be removed")
	}
	f.removed = ref
	return nil
}

func (f *fakeNetworks) NetworkPrune(context.Context, map[string][]string) (network.PruneReport, error) {
	return network.PruneReport{}, nil
}

func (f *fakeNetworks) NetworkConnect(_ context.Context, ref string, req network.ConnectRequest) error {
	f.connected = req
	return nil
}

func (f *fakeNetworks) NetworkDisconnect(_ context.Context, ref string, req network.DisconnectRequest) error {
	f.disconn = req
	return nil
}

func TestNetworkRoutes(t *testing.T) {
	fn := &fakeNetworks{}
	s := newTestServer(fakeBackend{fakeImages: &fakeImages{}, fakeContainers: &fakeContainers{}, fakeNetworks: fn})
	ct := map[string]string{"Content-Type": "application/json"}

	rec := do(t, s, http.MethodGet, `/v1.44/networks?filters={"driver":["bridge"]}`)
	if rec.Code != 200 || fn.listFilters["driver"][0] != "bridge" {
		t.Fatalf("list = %d %v", rec.Code, fn.listFilters)
	}
	if rec := do(t, s, http.MethodGet, "/networks/"); rec.Code != 200 {
		t.Fatalf("list with slash = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/networks?filters=x"); rec.Code != 400 {
		t.Fatalf("bad filters = %d", rec.Code)
	}
	rec = doBody(t, s, http.MethodPost, "/v1.44/networks/create", `{"Name":"app","Driver":"bridge","Labels":{"a":"1"}}`, ct)
	if rec.Code != 201 || fn.created.Name != "app" || fn.created.Labels["a"] != "1" || !strings.Contains(rec.Body.String(), `"Id":"n1"`) {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPost, "/networks/create", `{"Name":"dup"}`, ct); rec.Code != 409 {
		t.Fatalf("dup = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodPost, "/networks/create", `{`, ct); rec.Code != 400 {
		t.Fatalf("bad body = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/networks/app"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Containers":{}`) {
		t.Fatalf("inspect = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, "/networks/nope"); rec.Code != 404 {
		t.Fatalf("inspect missing = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodDelete, "/networks/app"); rec.Code != 204 || fn.removed != "app" {
		t.Fatalf("rm = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodDelete, "/networks/bridge"); rec.Code != 403 {
		t.Fatalf("rm bridge = %d", rec.Code)
	}
	rec = doBody(t, s, http.MethodPost, "/networks/app/connect", `{"Container":"web","EndpointConfig":{"Aliases":["db"]}}`, ct)
	if rec.Code != 200 || fn.connected.Container != "web" || fn.connected.EndpointConfig.Aliases[0] != "db" {
		t.Fatalf("connect = %d %+v", rec.Code, fn.connected)
	}
	rec = doBody(t, s, http.MethodPost, "/networks/app/disconnect", `{"Container":"web","Force":true}`, ct)
	if rec.Code != 200 || !fn.disconn.Force {
		t.Fatalf("disconnect = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodPost, "/networks/app/connect", `x`, ct); rec.Code != 400 {
		t.Fatalf("bad connect = %d", rec.Code)
	}
	rec = do(t, s, http.MethodPost, "/networks/prune")
	var pr network.PruneReport
	if rec.Code != 200 || jsonDecode(rec.Body.Bytes(), &pr) != nil || pr.NetworksDeleted == nil {
		t.Fatalf("prune = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodPost, "/networks/prune?filters=x"); rec.Code != 400 {
		t.Fatalf("bad prune filters = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPut, "/networks/app"); rec.Code == 200 {
		t.Fatal("unknown route answered 200")
	}
}

func jsonDecode(b []byte, v any) error { return json.Unmarshal(b, v) }
