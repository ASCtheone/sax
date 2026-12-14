package containerd

import (
	"errors"
	"sort"
	"strings"

	"github.com/containerd/containerd/v2/core/images"
	"github.com/distribution/reference"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/errs"
)

// normalizeRef turns a Docker-style reference (alpine, user/app:v1) into
// containerd's full name (docker.io/library/alpine:latest). A tag next to
// a digest (alpine:3.22@sha256:...) is dropped, as dockerd does: the
// digest names the image, and a pull stores it as repo@digest.
func normalizeRef(s string) (string, error) {
	named, err := reference.ParseNormalizedNamed(s)
	if err != nil {
		return "", errs.Invalid("invalid reference format: " + s)
	}
	if d, ok := named.(reference.Canonical); ok {
		if _, tagged := named.(reference.Tagged); tagged {
			c, err := reference.WithDigest(reference.TrimNamed(named), d.Digest())
			if err != nil {
				return "", errs.Invalid("invalid reference format: " + s)
			}
			return c.String(), nil
		}
	}
	return reference.TagNameOnly(named).String(), nil
}

// familiar is the short form Docker shows (alpine:latest).
func familiar(name string) string {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return name
	}
	return reference.FamiliarString(named)
}

// familiarRepo is the repository part of name (alpine, ghcr.io/o/r).
func familiarRepo(name string) string {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return name
	}
	return reference.FamiliarName(named)
}

// idPrefix returns the hex of an image ID or ID prefix ("sha256:abc",
// "abc"), or "" if s does not look like one.
func idPrefix(s string) string {
	s = strings.TrimPrefix(s, "sha256:")
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return ""
		}
	}
	return s
}

// imageGroup is one image as Docker shows it: every name pointing at the
// same target.
type imageGroup struct {
	Target  ocispec.Descriptor
	Names   []string // containerd names
	Tags    []string // familiar name:tag, sorted
	Digests []string // familiar repo@digest, sorted
	Created int64    // earliest record creation (unix)
}

// groupImages groups containerd image records by target digest, in order
// of first appearance.
func groupImages(imgs []images.Image) []imageGroup {
	var order []string
	byDigest := map[string]*imageGroup{}
	for _, img := range imgs {
		key := img.Target.Digest.String()
		g, ok := byDigest[key]
		if !ok {
			g = &imageGroup{Target: img.Target, Created: img.CreatedAt.Unix()}
			byDigest[key] = g
			order = append(order, key)
		}
		g.Names = append(g.Names, img.Name)
		if c := img.CreatedAt.Unix(); c < g.Created {
			g.Created = c
		}
		if isDangling(img.Name) { // an untagged build: <none>, no repo digest
			continue
		}
		repoDigest := familiarRepo(img.Name) + "@" + key
		if strings.Contains(img.Name, "@") {
			g.Digests = appendUnique(g.Digests, repoDigest)
			continue
		}
		g.Tags = append(g.Tags, familiar(img.Name))
		g.Digests = appendUnique(g.Digests, repoDigest)
	}
	out := make([]imageGroup, 0, len(order))
	for _, k := range order {
		g := byDigest[k]
		sort.Strings(g.Tags)
		sort.Strings(g.Digests)
		out = append(out, *g)
	}
	return out
}

// danglingRepo names untagged build results (<repo>@<digest>), as dockerd
// names them; such a name shows no tag and no repo digest.
const danglingRepo = "moby-dangling"

func isDangling(name string) bool {
	return strings.Contains(name, "@") && familiarRepo(name) == danglingRepo
}

// removeTargets is which of an image's names rmi deletes: the one asked
// for (full), else all of them, which needs force when more than one
// repository refers to it. Dangling build names are not repositories: they
// go with the last real name.
func removeTargets(names []string, full string, force bool) ([]string, error) {
	var real, dangling []string
	for _, n := range names {
		if isDangling(n) {
			dangling = append(dangling, n)
		} else {
			real = append(real, n)
		}
	}
	if full != "" && contains(real, full) {
		if len(real) > 1 {
			return []string{full}, nil
		}
		return append([]string{full}, dangling...), nil
	}
	if len(real) > 1 && !force {
		return nil, errors.New("image is referenced in multiple repositories")
	}
	return names, nil
}

// preferredName is the name a container records for its image: a real
// one when there is one.
func preferredName(names []string) string {
	for _, n := range names {
		if !isDangling(n) {
			return n
		}
	}
	return names[0]
}

func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// isTagged reports whether a containerd name carries a tag (not only a
// digest).
func isTagged(name string) bool {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return false
	}
	_, ok := named.(reference.Tagged)
	return ok
}
