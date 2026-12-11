package containerd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/registry"

	"github.com/asc/sax/engine/errs"
)

const (
	defaultSearchLimit = 25
	searchTimeout      = 30 * time.Second
	hubSearchEndpoint  = "https://index.docker.io/v1/"
)

var searchFilterKeys = map[string]bool{"is-automated": true, "is-official": true, "stars": true}

// searchClient is the HTTP client searches use; tests replace it.
var searchClient = &http.Client{Timeout: searchTimeout}

// SearchImages implements api.ImageRegistry (docker search), as dockerd's
// registry service does: the index's v1 search, filtered here.
func (b *Backend) SearchImages(ctx context.Context, term string, limit int, filters map[string][]string, auth *registry.AuthConfig) ([]registry.SearchResult, error) {
	f, err := parseSearchFilters(filters)
	if err != nil {
		return nil, err
	}
	if f.automated {
		return []registry.SearchResult{}, nil
	}
	if limit == 0 {
		limit = defaultSearchLimit
	}
	if limit < 1 || limit > 100 {
		return nil, errs.Invalid(fmt.Sprintf("limit %d is outside the range of [1, 100]", limit))
	}
	if strings.Contains(term, "://") {
		return nil, errs.Invalid(fmt.Sprintf("invalid repository name: repository name (%s) should not have a scheme", term))
	}
	endpoint, remote := searchEndpoint(term)
	res, err := searchIndex(ctx, endpoint, remote, limit, auth)
	if err != nil {
		return nil, err
	}
	return f.apply(res.Results), nil
}

type searchFilter struct {
	automated, hasOfficial, official bool
	minStars                         int
	hasStars                         bool
}

func parseSearchFilters(filters map[string][]string) (searchFilter, error) {
	var f searchFilter
	for k, vs := range filters {
		if !searchFilterKeys[k] {
			return f, errs.Invalid("invalid filter '" + k + "'")
		}
		for _, v := range vs {
			switch k {
			case "is-automated", "is-official":
				b, err := strconv.ParseBool(v)
				if err != nil {
					return f, errs.Invalid(fmt.Sprintf("invalid filter '%s=%s'", k, v))
				}
				if k == "is-automated" {
					f.automated = f.automated || b
				} else {
					f.hasOfficial, f.official = true, b
				}
			case "stars":
				n, err := strconv.Atoi(v)
				if err != nil {
					return f, errs.Invalid(fmt.Sprintf("invalid filter 'stars=%s'", v))
				}
				f.hasStars, f.minStars = true, max(f.minStars, n)
			}
		}
	}
	return f, nil
}

func (f searchFilter) apply(in []registry.SearchResult) []registry.SearchResult {
	out := []registry.SearchResult{}
	for _, r := range in {
		if (f.hasOfficial && r.IsOfficial != f.official) || (f.hasStars && r.StarCount < f.minStars) {
			continue
		}
		r.IsAutomated = false //nolint:staticcheck // deprecated field, always false as dockerd sends it
		out = append(out, r)
	}
	return out
}

// searchEndpoint splits "host/name" into the host's v1 endpoint and the
// name; without a host part it is Docker Hub, whose official images are
// searched without "library/".
func searchEndpoint(term string) (endpoint, remote string) {
	host, rest, ok := strings.Cut(term, "/")
	if !ok || (!strings.ContainsAny(host, ".:") && host != "localhost") {
		return hubSearchEndpoint, strings.TrimPrefix(term, "library/")
	}
	if registryHost(host) == hubHost {
		return hubSearchEndpoint, strings.TrimPrefix(rest, "library/")
	}
	return "https://" + host + "/v1/", rest
}

func searchIndex(ctx context.Context, endpoint, term string, limit int, auth *registry.AuthConfig) (registry.SearchResults, error) {
	var out registry.SearchResults
	u := endpoint + "search?q=" + url.QueryEscape(term) + "&n=" + strconv.Itoa(limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return out, errs.Invalid("error building request: " + err.Error())
	}
	req.Header.Set("X-Docker-Token", "true")
	if auth != nil && auth.Username != "" && auth.Password != "" {
		req.SetBasicAuth(auth.Username, auth.Password)
	}
	resp, err := searchClient.Do(req)
	if err != nil {
		return out, fmt.Errorf("search %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("unexpected status code %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, fmt.Errorf("error decoding registry search results: %w", err)
	}
	return out, nil
}
