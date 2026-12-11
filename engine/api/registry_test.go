package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/registry"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/errs"
)

func (f *fakeImages) SearchImages(_ context.Context, term string, limit int, filters map[string][]string, auth *registry.AuthConfig) ([]registry.SearchResult, error) {
	user := ""
	if auth != nil {
		user = auth.Username
	}
	f.searched = append(f.searched, fmt.Sprintf("%s %d %v %s", term, limit, filters, user))
	if term == "boom" {
		return nil, errs.Invalid("limit 101 is outside the range of [1, 100]")
	}
	return []registry.SearchResult{{Name: "alpine", IsOfficial: true, StarCount: 5}}, nil
}

func (f *fakeImages) DistributionInspect(_ context.Context, name string, _ *registry.AuthConfig) (registry.DistributionInspect, error) {
	if name == "missing" {
		return registry.DistributionInspect{}, errs.NotFound("not found")
	}
	return registry.DistributionInspect{Descriptor: ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex, Digest: "sha256:aa", Size: 9},
		Platforms: []ocispec.Platform{{OS: "linux", Architecture: name}}}, nil
}

func (f *fakeImages) ImageAttestations(_ context.Context, name string, o AttestationOptions) ([]image.AttestationStatement, error) {
	p := ""
	if o.Platform != nil {
		p = o.Platform.Architecture
	}
	f.attested = append(f.attested, fmt.Sprintf("%s %s %v %v", name, p, o.PredicateTypes, o.Statement))
	return []image.AttestationStatement{}, nil
}

func TestSearchRoute(t *testing.T) {
	fi := &fakeImages{}
	s := imagesServer(fi)
	rec := doBody(t, s, http.MethodGet, `/images/search?term=alpine&limit=5&filters={"is-official":["true"]}`, "", map[string]string{"X-Registry-Auth": "not base64!"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"alpine"`) {
		t.Fatalf("search = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodGet, "/images/search?term=x&limit=-1", "", nil); rec.Code != 400 {
		t.Fatalf("bad limit = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodGet, "/images/search?term=x&filters={", "", nil); rec.Code != 400 {
		t.Fatalf("bad filters = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodGet, "/images/search?term=boom", "", nil); rec.Code != 400 {
		t.Fatalf("backend error = %d", rec.Code)
	}
	if got := fi.searched[0]; got != "alpine 5 map[is-official:[true]] " {
		t.Fatalf("searched %q", got)
	}
}

func TestDistributionRoute(t *testing.T) {
	s := imagesServer(&fakeImages{})
	rec := doBody(t, s, http.MethodGet, "/distribution/ghcr.io/o/arm64:v1/json", "", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"architecture":"ghcr.io/o/arm64:v1"`) {
		t.Fatalf("inspect = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodGet, "/distribution/missing/json", "", nil); rec.Code != 404 {
		t.Fatalf("missing = %d", rec.Code)
	}
}

func TestAttestationsRoute(t *testing.T) {
	fi := &fakeImages{}
	s := imagesServer(fi)
	rec := doBody(t, s, http.MethodGet, `/images/ghcr.io/o/r:v1/attestations?platform={"os":"linux","architecture":"amd64"}&type=a&type=b&statement=1`, "", nil)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("attestations = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodGet, `/images/x/attestations?platform={`, "", nil); rec.Code != 400 {
		t.Fatalf("bad platform = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodGet, `/images/x/attestations?platform={}&platform={}`, "", nil); rec.Code != 400 {
		t.Fatalf("two platforms = %d", rec.Code)
	}
	if got := strings.Join(fi.attested, "|"); got != "ghcr.io/o/r:v1 amd64 [a b] true" {
		t.Fatalf("calls %q", got)
	}
}

func TestVolumeUpdateUnavailable(t *testing.T) {
	s := newTestServer(fakeBackend{})
	rec := doBody(t, s, http.MethodPut, "/volumes/data?version=1", `{}`, nil)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "only valid for cluster volumes") {
		t.Fatalf("update = %d %s", rec.Code, rec.Body)
	}
}
