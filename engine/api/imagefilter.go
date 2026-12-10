package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/image"

	"github.com/asc/sax/engine/errs"
)

// imageFilter is GET /images/json?filters=, as dockerd reads it: every
// given filter must match.
type imageFilter struct {
	dangling      *bool
	references    []string
	labels        []string // key or key=value
	before, since int64    // unix seconds; 0: unset
	until         time.Time
	hasBefore     bool
	hasSince      bool
}

// createdOf returns an image's creation time (for before and since).
type createdOf func(ctx context.Context, name string) (time.Time, error)

func newImageFilter(ctx context.Context, f map[string][]string, created createdOf, now time.Time) (imageFilter, error) {
	var out imageFilter
	for k, vals := range f {
		switch k {
		case "dangling":
			for _, v := range vals {
				b, err := strictBool(v)
				if err != nil {
					return out, err
				}
				out.dangling = &b
			}
		case "reference":
			out.references = vals
		case "label":
			out.labels = vals
		case "before", "since":
			t, err := created(ctx, vals[len(vals)-1])
			if err != nil {
				return out, err
			}
			if k == "before" {
				out.before, out.hasBefore = t.Unix(), true
			} else {
				out.since, out.hasSince = t.Unix(), true
			}
		case "until":
			t, err := ParseTimestamp(vals[len(vals)-1], now)
			if err != nil {
				return out, errs.Invalid(err.Error())
			}
			out.until = t
		default:
			return out, errs.Invalid("invalid filter '" + k + "'")
		}
	}
	return out, nil
}

func strictBool(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	}
	return false, errs.Invalid(fmt.Sprintf("invalid filter 'dangling=%s'", v))
}

func (f imageFilter) apply(list []image.Summary) []image.Summary {
	out := make([]image.Summary, 0, len(list))
	for _, s := range list {
		if f.ok(s) {
			out = append(out, s)
		}
	}
	return out
}

func (f imageFilter) ok(s image.Summary) bool {
	// dangling: no name at all (an image pulled by digest is not)
	if f.dangling != nil && *f.dangling != (len(s.RepoTags) == 0 && len(s.RepoDigests) == 0) {
		return false
	}
	if f.hasBefore && s.Created >= f.before || f.hasSince && s.Created <= f.since {
		return false
	}
	if !f.until.IsZero() && s.Created >= f.until.Unix() {
		return false
	}
	for _, l := range f.labels {
		k, v, withValue := strings.Cut(l, "=")
		got, ok := s.Labels[k]
		if !ok || withValue && got != v {
			return false
		}
	}
	return len(f.references) == 0 || matchesReference(s, f.references)
}

// matchesReference: any pattern (a familiar-name glob, alpine or
// */app:v*) matches any of the image's tags or digests.
func matchesReference(s image.Summary, patterns []string) bool {
	for _, name := range append(append([]string{}, s.RepoTags...), s.RepoDigests...) {
		named, err := reference.ParseNormalizedNamed(name)
		if err != nil {
			continue
		}
		for _, p := range patterns {
			if ok, _ := reference.FamiliarMatch(p, named); ok {
				return true
			}
			// a bare repository pattern matches all its tags
			if _, tagged := named.(reference.Tagged); tagged && !strings.ContainsAny(p, ":@") {
				if ok, _ := reference.FamiliarMatch(p, reference.TrimNamed(named)); ok {
					return true
				}
			}
		}
	}
	return false
}
