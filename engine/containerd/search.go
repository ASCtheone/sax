package containerd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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

// searchClient is the HTTP client searches use; tests replace it. It
// refuses redirects from https to http, which would carry the
// Authorization header in clear (Go only drops it for another host).
var searchClient = &http.Client{Timeout: searchTimeout, CheckRedirect: noDowngrade}

func noDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refusing redirect from https to %s", req.URL.Redacted())
	}
	return nil
}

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
	endpoint, remote, err := searchEndpoint(term)
	if err != nil {
		return nil, err
	}
	res, err := searchIndex(ctx, endpoint, remote, limit, auth)
	if err != nil && isLoopbackEndpoint(endpoint) {
		// like dockerd's insecure local registries: plain http as a fallback
		res, err = searchIndex(ctx, "http://"+strings.TrimPrefix(endpoint, "https://"), remote, limit, auth)
	}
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
				b, err := filterBool(k, vs)
				if err != nil {
					return f, err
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

// filterBool is dockerd's GetBoolOrDefault: true/1 or false/0, and the
// same answer from every value.
func filterBool(key string, vals []string) (bool, error) {
	seen := map[bool]bool{}
	for _, v := range vals {
		switch strings.ToLower(v) {
		case "true", "1":
			seen[true] = true
		case "false", "0":
			seen[false] = true
		default:
			return false, errs.Invalid(fmt.Sprintf("invalid filter '%s=%s'", key, v))
		}
	}
	if len(seen) > 1 {
		return false, errs.Invalid(fmt.Sprintf("invalid filter '%s': conflicting values", key))
	}
	return seen[true], nil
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
func searchEndpoint(term string) (endpoint, remote string, err error) {
	host, rest, ok := strings.Cut(term, "/")
	if !ok || (!strings.ContainsAny(host, ".:") && host != "localhost") {
		return hubSearchEndpoint, strings.TrimPrefix(term, "library/"), nil
	}
	if registryHost(host) == hubHost {
		return hubSearchEndpoint, strings.TrimPrefix(rest, "library/"), nil
	}
	if u, perr := url.Parse("https://" + host); perr != nil || u.Host != host || u.User != nil || strings.ContainsAny(host, "@?#\\") {
		return "", "", errs.Invalid(fmt.Sprintf("invalid registry host %q", host))
	}
	return "https://" + host + "/v1/", rest, nil
}

// isLoopbackEndpoint: a registry on this machine (localhost, 127.x, ::1).
func isLoopbackEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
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
