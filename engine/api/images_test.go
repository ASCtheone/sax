package api

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/registry"

	"github.com/asc/sax/engine/errs"
)

type fakeImages struct {
	pulled  []PullOptions
	pullErr error
	early   bool // fail before sending progress
	removed []string
	tagged  []string
}

func (f *fakeImages) PullImage(_ context.Context, o PullOptions, progress func(jsonstream.Message)) error {
	f.pulled = append(f.pulled, o)
	if f.pullErr != nil && f.early {
		return f.pullErr
	}
	progress(jsonstream.Message{Status: "Pulling from library/alpine", ID: "latest"})
	return f.pullErr
}

func (f *fakeImages) ListImages(context.Context, ListOptions) ([]image.Summary, error) {
	return []image.Summary{{ID: "sha256:abc", RepoTags: []string{"alpine:latest"}}}, nil
}

func (f *fakeImages) InspectImage(_ context.Context, name string) (image.InspectResponse, error) {
	if name != "ghcr.io/o/r:v1" && name != "alpine" {
		return image.InspectResponse{}, errs.NotFound("No such image: " + name)
	}
	return image.InspectResponse{ID: "sha256:abc", RepoTags: []string{name}}, nil
}

func (f *fakeImages) RemoveImage(_ context.Context, name string, force bool) ([]image.DeleteResponse, error) {
	if name == "busy" && !force {
		return nil, errs.Conflict("conflict: image is in use")
	}
	f.removed = append(f.removed, name)
	return []image.DeleteResponse{{Untagged: name}}, nil
}

func (f *fakeImages) TagImage(_ context.Context, src, repo, tag string) error {
	f.tagged = append(f.tagged, src+"->"+repo+":"+tag)
	return nil
}

func imagesServer(fi *fakeImages) *Server {
	return newTestServer(fakeBackend{images: fi})
}

func TestPullStreamsProgress(t *testing.T) {
	fi := &fakeImages{}
	s := imagesServer(fi)
	req := httptest.NewRequest(http.MethodPost, "/v1.56/images/create?fromImage=alpine&tag=latest&platform=linux/arm64", nil)
	auth, _ := json.Marshal(registry.AuthConfig{Username: "u", Password: "p"})
	req.Header.Set(registry.AuthHeader, base64.URLEncoding.EncodeToString(auth))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(fi.pulled) != 1 || fi.pulled[0].Ref != "alpine:latest" || fi.pulled[0].Platform != "linux/arm64" ||
		fi.pulled[0].Auth == nil || fi.pulled[0].Auth.Username != "u" {
		t.Fatalf("pull options = %+v", fi.pulled)
	}
	var m jsonstream.Message
	if err := json.NewDecoder(rec.Body).Decode(&m); err != nil || m.ID != "latest" {
		t.Fatalf("first message = %+v %v", m, err)
	}
}

func TestPullErrorBeforeAndDuringStream(t *testing.T) {
	early := imagesServer(&fakeImages{pullErr: errs.Invalid("invalid reference format: Bad"), early: true})
	rec := do(t, early, http.MethodPost, "/images/create?fromImage=Bad")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("early error status = %d", rec.Code)
	}
	late := imagesServer(&fakeImages{pullErr: errs.NotFound("manifest unknown")})
	rec = do(t, late, http.MethodPost, "/images/create?fromImage=alpine&tag=nope")
	if rec.Code != http.StatusOK {
		t.Fatalf("late error status = %d", rec.Code)
	}
	sc := bufio.NewScanner(rec.Body)
	var last string
	for sc.Scan() {
		last = sc.Text()
	}
	if !strings.Contains(last, `"errorDetail":{"message":"manifest unknown"}`) || !strings.Contains(last, `"error":"manifest unknown"`) {
		t.Fatalf("last line = %s", last)
	}
	if rec := do(t, late, http.MethodPost, "/images/create"); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing fromImage = %d", rec.Code)
	}
	if rec := do(t, late, http.MethodPost, "/images/create?fromSrc=-"); rec.Code != http.StatusNotImplemented {
		t.Fatalf("import = %d", rec.Code)
	}
}

func TestListInspectRemoveTag(t *testing.T) {
	fi := &fakeImages{}
	s := imagesServer(fi)
	if rec := do(t, s, http.MethodGet, "/v1.56/images/json?all=1"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"alpine:latest"`) {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, "/images/ghcr.io/o/r:v1/json"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ghcr.io/o/r:v1"`) {
		t.Fatalf("inspect = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, "/images/missing/json"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "No such image: missing") {
		t.Fatalf("inspect missing = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodDelete, "/images/ghcr.io/o/r:v1"); rec.Code != http.StatusOK || len(fi.removed) != 1 {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodDelete, "/images/busy"); rec.Code != http.StatusConflict {
		t.Fatalf("remove busy = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodDelete, "/images/busy?force=1"); rec.Code != http.StatusOK {
		t.Fatalf("force remove = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPost, "/images/alpine/tag?repo=me/app&tag=v2"); rec.Code != http.StatusCreated || fi.tagged[0] != "alpine->me/app:v2" {
		t.Fatalf("tag = %d %v", rec.Code, fi.tagged)
	}
	if rec := do(t, s, http.MethodPost, "/images/alpine/tag"); rec.Code != http.StatusBadRequest {
		t.Fatalf("tag without repo = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPut, "/images/alpine/json"); rec.Code != http.StatusNotFound {
		t.Fatalf("PUT = %d", rec.Code)
	}
}

func TestDecodeAuth(t *testing.T) {
	raw, _ := json.Marshal(registry.AuthConfig{Username: "u"})
	for _, enc := range []string{base64.URLEncoding.EncodeToString(raw), base64.RawURLEncoding.EncodeToString(raw), base64.StdEncoding.EncodeToString(raw)} {
		a, err := decodeAuth(enc)
		if err != nil || a == nil || a.Username != "u" {
			t.Fatalf("decodeAuth(%q) = %+v %v", enc, a, err)
		}
	}
	if a, err := decodeAuth(""); a != nil || err != nil {
		t.Fatal("empty header must mean no auth")
	}
	if _, err := decodeAuth("!!!"); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestParseBool(t *testing.T) {
	for in, want := range map[string]bool{"1": true, "true": true, "True": true, "0": false, "": false, "false": false} {
		if parseBool(in) != want {
			t.Errorf("parseBool(%q) != %v", in, want)
		}
	}
}
