package containerd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/registry"

	"github.com/asc/sax/engine/errs"
)

func TestSearchEndpoint(t *testing.T) {
	tests := []struct{ term, endpoint, remote string }{
		{"alpine", hubSearchEndpoint, "alpine"},
		{"library/alpine", hubSearchEndpoint, "alpine"},
		{"bitnami/redis", hubSearchEndpoint, "bitnami/redis"},
		{"docker.io/library/nginx", hubSearchEndpoint, "nginx"},
		{"index.docker.io/foo/bar", hubSearchEndpoint, "foo/bar"},
		{"reg.example.com/team/app", "https://reg.example.com/v1/", "team/app"},
		{"localhost/app", "https://localhost/v1/", "app"},
		{"myhost:5000/app", "https://myhost:5000/v1/", "app"},
	}
	for _, tt := range tests {
		e, r, err := searchEndpoint(tt.term)
		if err != nil || e != tt.endpoint || r != tt.remote {
			t.Errorf("searchEndpoint(%q) = %q %q, want %q %q", tt.term, e, r, tt.endpoint, tt.remote)
		}
	}
}

func TestSearchEndpointRejectsUserinfo(t *testing.T) {
	for _, term := range []string{"a@evil.com/x", "user:pw@reg.example.com/x"} {
		if _, _, err := searchEndpoint(term); errs.Status(err) != 400 {
			t.Errorf("%q: %v", term, err)
		}
	}
}

func TestIsLoopbackEndpoint(t *testing.T) {
	for ep, want := range map[string]bool{
		"https://localhost:5000/v1/": true, "https://127.0.0.1:5000/v1/": true, "https://[::1]:5000/v1/": true,
		"https://reg.example.com/v1/": false, "http://localhost/v1/": false,
	} {
		if got := isLoopbackEndpoint(ep); got != want {
			t.Errorf("%s = %v", ep, got)
		}
	}
}

func TestNoDowngrade(t *testing.T) {
	from, _ := http.NewRequest(http.MethodGet, "https://reg.example.com/v1/search", http.NoBody)
	same, _ := http.NewRequest(http.MethodGet, "https://reg.example.com/v1/x", http.NoBody)
	down, _ := http.NewRequest(http.MethodGet, "http://reg.example.com/v1/x", http.NoBody)
	if noDowngrade(same, []*http.Request{from}) != nil || noDowngrade(down, []*http.Request{from}) == nil {
		t.Fatal("redirect policy")
	}
}

func TestSearchFilters(t *testing.T) {
	all := []registry.SearchResult{
		{Name: "alpine", IsOfficial: true, StarCount: 11000, IsAutomated: true},
		{Name: "me/alpine", StarCount: 3},
		{Name: "you/alpine", StarCount: 40},
	}
	tests := []struct {
		filters map[string][]string
		want    string
		err     string
	}{
		{nil, "alpine,me/alpine,you/alpine", ""},
		{map[string][]string{"is-official": {"true"}}, "alpine", ""},
		{map[string][]string{"is-official": {"false"}}, "me/alpine,you/alpine", ""},
		{map[string][]string{"stars": {"10", "30"}}, "alpine,you/alpine", ""},
		{map[string][]string{"stars": {"x"}}, "", "invalid filter 'stars=x'"},
		{map[string][]string{"is-official": {"maybe"}}, "", "invalid filter 'is-official=maybe'"},
		{map[string][]string{"nope": {"1"}}, "", "invalid filter 'nope'"},
		{map[string][]string{"is-official": {"1"}}, "alpine", ""},
		{map[string][]string{"is-official": {"t"}}, "", "invalid filter 'is-official=t'"},
		{map[string][]string{"is-official": {"true", "false"}}, "", "invalid filter 'is-official': conflicting values"},
	}
	for _, tt := range tests {
		f, err := parseSearchFilters(tt.filters)
		if tt.err != "" {
			if err == nil || err.Error() != tt.err || errs.Status(err) != 400 {
				t.Errorf("%v: err %v", tt.filters, err)
			}
			continue
		}
		var names []string
		for _, r := range f.apply(all) {
			if r.IsAutomated { //nolint:staticcheck // checking the deprecated field is cleared
				t.Errorf("is_automated kept")
			}
			names = append(names, r.Name)
		}
		if got := strings.Join(names, ","); got != tt.want {
			t.Errorf("%v: got %s, want %s", tt.filters, got, tt.want)
		}
	}
}

func TestSearchImages(t *testing.T) {
	var gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		u, p, _ := r.BasicAuth()
		gotAuth = u + ":" + p
		if strings.Contains(r.URL.RawQuery, "q=boom") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"query":"alpine","num_results":1,"results":[{"name":"alpine","is_official":true,"star_count":5,"description":"d"}]}`))
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	old := searchClient
	searchClient = srv.Client()
	searchClient.Transport = rewriteTo(srv.URL)
	defer func() { searchClient = old }()

	b := &Backend{}
	ctx := context.Background()
	res, err := b.SearchImages(ctx, host+"/alpine", 0, nil, &registry.AuthConfig{Username: "u", Password: "p"})
	if err != nil || len(res) != 1 || res[0].Name != "alpine" || res[0].Description != "d" {
		t.Fatalf("search = %+v %v", res, err)
	}
	if gotQuery != "q=alpine&n=25" || gotAuth != "u:p" {
		t.Fatalf("query %q auth %q", gotQuery, gotAuth)
	}
	if res, err := b.SearchImages(ctx, "x", 0, map[string][]string{"is-automated": {"true"}}, nil); err != nil || len(res) != 0 || res == nil {
		t.Fatalf("automated = %v %v", res, err)
	}
	for _, c := range []struct {
		term  string
		limit int
		code  int
	}{{"x", 101, 400}, {"x", -1, 400}, {"https://x/y", 0, 400}, {host + "/boom", 0, 500}} {
		if _, err := b.SearchImages(ctx, c.term, c.limit, nil, nil); errs.Status(err) != c.code {
			t.Errorf("%s limit %d: %v (%d)", c.term, c.limit, err, errs.Status(err))
		}
	}
}

// rewriteTo sends every request to base, keeping path and query.
type rewriteTo string

func (base rewriteTo) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = "http", strings.TrimPrefix(string(base), "http://")
	return http.DefaultTransport.RoundTrip(r2)
}
