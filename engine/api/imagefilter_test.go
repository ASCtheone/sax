package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/image"

	"github.com/asc/sax/engine/errs"
)

func TestImageFilter(t *testing.T) {
	list := []image.Summary{
		{ID: "a", RepoTags: []string{"alpine:3.22"}, RepoDigests: []string{"alpine@sha256:" + strings.Repeat("1", 64)}, Created: 100},
		{ID: "b", RepoTags: []string{"ghcr.io/o/app:v1", "app:dev"}, Created: 200, Labels: map[string]string{"team": "core", "x": ""}},
		{ID: "c", Created: 300, Labels: map[string]string{"team": "web"}},
		{ID: "d", RepoDigests: []string{"busybox@sha256:" + strings.Repeat("2", 64)}, Created: 50}, // pulled by digest
	}
	created := func(_ context.Context, name string) (time.Time, error) {
		switch name {
		case "b":
			return time.Unix(200, 0), nil
		}
		return time.Time{}, errs.NotFound("No such image: " + name)
	}
	now := time.Unix(1000, 0)
	for _, c := range []struct {
		f    map[string][]string
		want string
	}{
		{nil, "abcd"},
		{map[string][]string{"dangling": {"true"}}, "c"},
		{map[string][]string{"dangling": {"false"}}, "abd"},
		{map[string][]string{"reference": {"alpine"}}, "a"},
		{map[string][]string{"reference": {"alpine:3.*"}}, "a"},
		{map[string][]string{"reference": {"app"}}, "b"},
		{map[string][]string{"reference": {"ghcr.io/o/*"}}, "b"},
		{map[string][]string{"reference": {"alpine", "app:dev"}}, "ab"},
		{map[string][]string{"reference": {"app:v2"}}, ""},
		{map[string][]string{"reference": {"busybox"}}, "d"}, // pulled by digest only
		{map[string][]string{"label": {"team"}}, "bc"},
		{map[string][]string{"label": {"team=core"}}, "b"},
		{map[string][]string{"label": {"team=core", "x"}}, "b"},
		{map[string][]string{"before": {"b"}}, "ad"},
		{map[string][]string{"since": {"b"}}, "c"},
		{map[string][]string{"until": {"250"}}, "abd"},
		{map[string][]string{"dangling": {"false"}, "label": {"team"}}, "b"},
	} {
		f, err := newImageFilter(context.Background(), c.f, created, now)
		if err != nil {
			t.Fatalf("%v: %v", c.f, err)
		}
		var got string
		for _, s := range f.apply(list) {
			got += s.ID
		}
		if got != c.want {
			t.Errorf("%v = %q, want %q", c.f, got, c.want)
		}
	}
	for _, bad := range []map[string][]string{
		{"dangling": {"maybe"}}, {"bogus": {"x"}}, {"until": {"soon"}}, {"before": {"ghost"}},
	} {
		if _, err := newImageFilter(context.Background(), bad, created, now); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if _, err := newImageFilter(context.Background(), map[string][]string{"since": {"ghost"}}, created, now); !errs.IsNotFound(err) {
		t.Errorf("missing since image = %v", err)
	}
}

func TestListImagesFilters(t *testing.T) {
	s := imagesServer(&fakeImages{})
	q := func(f string) string { return "/images/json?filters=" + url.QueryEscape(f) }
	if rec := do(t, s, http.MethodGet, q(`{"reference":["alpine"]}`)); rec.Code != 200 || !strings.Contains(rec.Body.String(), "alpine:latest") {
		t.Fatalf("reference = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, q(`{"dangling":["true"]}`)); rec.Code != 200 || rec.Body.String() != "[]\n" {
		t.Fatalf("dangling = %d %q", rec.Code, rec.Body)
	}
	for _, f := range []string{`{"bogus":["x"]}`, `{"dangling":["x"]}`, `not-json`} {
		if rec := do(t, s, http.MethodGet, q(f)); rec.Code != 400 {
			t.Errorf("%s = %d", f, rec.Code)
		}
	}
	if rec := do(t, s, http.MethodGet, q(`{"since":["alpine"]}`)); rec.Code != 200 || rec.Body.String() != "[]\n" {
		t.Errorf("since alpine = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, q(`{"before":["ghost"]}`)); rec.Code != 404 {
		t.Errorf("before ghost = %d", rec.Code)
	}
}
