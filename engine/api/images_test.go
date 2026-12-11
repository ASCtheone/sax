package api

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/registry"

	"github.com/asc/sax/engine/errs"
)

type fakeImages struct {
	searched []string
	attested []string
	pulled   []PullOptions
	pullErr  error
	early    bool // fail before sending progress
	removed  []string
	tagged   []string
	pushed   []PushOptions
	pushErr  error
	exported []string
	pruned   []PruneOptions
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
	return newTestServer(fakeBackend{fakeImages: fi})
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

// --- 1.1b: push, auth, save/load, history, prune ---

func (f *fakeImages) PushImage(_ context.Context, o PushOptions, progress func(jsonstream.Message)) error {
	f.pushed = append(f.pushed, o)
	progress(jsonstream.Message{Status: "Pushed", ID: "aaaaaaaaaaaa"})
	return f.pushErr
}

func (f *fakeImages) Login(_ context.Context, a registry.AuthConfig) (registry.AuthResponse, error) {
	if a.Password != "good" {
		return registry.AuthResponse{}, errs.Unauthorized("unauthorized: incorrect username or password")
	}
	return registry.AuthResponse{Status: "Login Succeeded"}, nil
}

func (f *fakeImages) ExportImages(_ context.Context, names []string, w io.Writer) error {
	for _, n := range names {
		if n == "missing" {
			return errs.NotFound("No such image: missing")
		}
	}
	f.exported = append(f.exported, names...)
	_, err := io.WriteString(w, "TAR")
	return err
}

func (f *fakeImages) LoadImages(_ context.Context, r io.Reader, progress func(jsonstream.Message)) error {
	b, _ := io.ReadAll(r)
	if string(b) != "TAR" {
		return errs.Invalid("unrecognized image archive")
	}
	progress(jsonstream.Message{Stream: "Loaded image: alpine:3.22\n"})
	return nil
}

func (f *fakeImages) ImageHistory(_ context.Context, name string) ([]image.HistoryResponseItem, error) {
	if name != "alpine" {
		return nil, errs.NotFound("No such image: " + name)
	}
	return []image.HistoryResponseItem{{ID: "sha256:abc", CreatedBy: "/bin/sh"}}, nil
}

func (f *fakeImages) PruneImages(_ context.Context, o PruneOptions) (image.PruneReport, error) {
	f.pruned = append(f.pruned, o)
	return image.PruneReport{ImagesDeleted: []image.DeleteResponse{{Deleted: "sha256:abc"}}, SpaceReclaimed: 42}, nil
}

func doBody(t *testing.T, h http.Handler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPush(t *testing.T) {
	fi := &fakeImages{}
	s := imagesServer(fi)
	auth, _ := json.Marshal(registry.AuthConfig{Username: "u", Password: "p"})
	rec := doBody(t, s, http.MethodPost, "/images/localhost:5000/app/push?tag=v1", "",
		map[string]string{registry.AuthHeader: base64.URLEncoding.EncodeToString(auth)})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Pushed"`) {
		t.Fatalf("push = %d %s", rec.Code, rec.Body)
	}
	if fi.pushed[0].Name != "localhost:5000/app" || fi.pushed[0].Tag != "v1" || fi.pushed[0].Auth.Username != "u" {
		t.Fatalf("push options = %+v", fi.pushed[0])
	}
	late := imagesServer(&fakeImages{pushErr: errs.Unauthorized("denied")})
	rec = do(t, late, http.MethodPost, "/images/app/push")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"error":"denied"`) {
		t.Fatalf("push error = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPost, "/images/app/push", "", map[string]string{registry.AuthHeader: "!!!"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad auth = %d", rec.Code)
	}
}

func TestAuth(t *testing.T) {
	s := imagesServer(&fakeImages{})
	rec := doBody(t, s, http.MethodPost, "/v1.56/auth", `{"username":"u","password":"good"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Login Succeeded") {
		t.Fatalf("auth = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPost, "/auth", `{"username":"u","password":"bad"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad password = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodPost, "/auth", `{`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d", rec.Code)
	}
}

func TestSaveLoad(t *testing.T) {
	fi := &fakeImages{}
	s := imagesServer(fi)
	rec := do(t, s, http.MethodGet, "/images/get?names=alpine&names=ghcr.io/o/r:v1")
	if rec.Code != http.StatusOK || rec.Body.String() != "TAR" || rec.Header().Get("Content-Type") != "application/x-tar" {
		t.Fatalf("save = %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	if len(fi.exported) != 2 || fi.exported[1] != "ghcr.io/o/r:v1" {
		t.Fatalf("exported = %v", fi.exported)
	}
	if rec := do(t, s, http.MethodGet, "/images/ghcr.io/o/r:v1/get"); rec.Code != http.StatusOK || fi.exported[2] != "ghcr.io/o/r:v1" {
		t.Fatalf("save one = %d %v", rec.Code, fi.exported)
	}
	if rec := do(t, s, http.MethodGet, "/images/get?names=missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("save missing = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/images/get"); rec.Code != http.StatusBadRequest {
		t.Fatalf("save without names = %d", rec.Code)
	}
	rec = doBody(t, s, http.MethodPost, "/images/load", "TAR", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Loaded image: alpine:3.22") {
		t.Fatalf("load = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPost, "/images/load?quiet=1", "junk", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("load junk = %d", rec.Code)
	}
}

func TestHistoryAndPrune(t *testing.T) {
	fi := &fakeImages{}
	s := imagesServer(fi)
	if rec := do(t, s, http.MethodGet, "/images/alpine/history"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"/bin/sh"`) {
		t.Fatalf("history = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, "/images/nope/history"); rec.Code != http.StatusNotFound {
		t.Fatalf("history missing = %d", rec.Code)
	}
	rec := do(t, s, http.MethodPost, `/images/prune?filters=%7B%22dangling%22%3A%7B%22false%22%3Atrue%7D%7D`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"SpaceReclaimed":42`) || !fi.pruned[0].All {
		t.Fatalf("prune -a = %d %s %+v", rec.Code, rec.Body, fi.pruned)
	}
	if rec := do(t, s, http.MethodPost, "/images/prune"); rec.Code != http.StatusOK || fi.pruned[1].All {
		t.Fatalf("prune = %d %+v", rec.Code, fi.pruned)
	}
	q := url.QueryEscape(`{"until":["24h"],"label":["a=b"],"label!":["keep"]}`)
	if rec := do(t, s, http.MethodPost, "/images/prune?filters="+q); rec.Code != http.StatusOK {
		t.Fatalf("filtered prune = %d %s", rec.Code, rec.Body)
	}
	if o := fi.pruned[2]; o.Until.IsZero() || time.Since(o.Until) < 23*time.Hour || o.Labels[0] != "a=b" || o.NotWith[0] != "keep" {
		t.Fatalf("prune options = %+v", o)
	}
	for _, bad := range []string{`{"until":["soon"]}`, `{"reference":["x"]}`} {
		if rec := do(t, s, http.MethodPost, "/images/prune?filters="+url.QueryEscape(bad)); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", bad, rec.Code)
		}
	}
}

func TestParseFilters(t *testing.T) {
	tests := []struct {
		in      string
		want    map[string][]string
		wantErr bool
	}{
		{"", map[string][]string{}, false},
		{`{"dangling":["true"]}`, map[string][]string{"dangling": {"true"}}, false},
		{`{"dangling":{"false":true}}`, map[string][]string{"dangling": {"false"}}, false},
		{`{`, nil, true},
		{`{"dangling":3}`, nil, true},
	}
	for _, tt := range tests {
		got, err := parseFilters(tt.in)
		if (err != nil) != tt.wantErr {
			t.Fatalf("parseFilters(%q) err = %v", tt.in, err)
		}
		if !tt.wantErr && fmt.Sprint(got) != fmt.Sprint(tt.want) {
			t.Fatalf("parseFilters(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
