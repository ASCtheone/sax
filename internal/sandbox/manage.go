package sandbox

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// sandboxNetwork is sandbox name's network, which sax must have made.
func sandboxNetwork(ctx context.Context, e Engine, name string) (network.Inspect, error) {
	netName := NetworkName(name)
	n, err := e.NetworkInspect(ctx, netName, client.NetworkInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
		return network.Inspect{}, fmt.Errorf("no sandbox %s", name)
	case err != nil:
		return network.Inspect{}, fmt.Errorf("inspect network %s: %w", netName, err)
	case n.Network.Labels[LabelName] != name:
		return network.Inspect{}, fmt.Errorf("network %s: %w", netName, ErrNotSandbox)
	}
	return n.Network, nil
}

// Logs writes sandbox name's proxy decisions to out: the last tail (0:
// all the engine kept), then, with follow, each new one until ctx ends.
func Logs(ctx context.Context, e Engine, name string, tail int, follow bool, out io.Writer) error {
	n, err := sandboxNetwork(ctx, e, name)
	if err != nil {
		return err
	}
	a, err := apiOf(e, "sandbox logs")
	if err != nil {
		return err
	}
	return a.EgressLog(ctx, n.Name, tail, follow, func(d Decision) error {
		_, err := fmt.Fprintln(out, d.String())
		return err
	})
}

// splitRules is an allow-list option as rules: comma or space separated,
// as the engine reads it.
func splitRules(spec string) []string {
	return strings.FieldsFunc(spec, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// sameRule compares rules as the engine does: host names ignore case
// and a trailing dot.
func sameRule(a, b string) bool {
	norm := func(r string) string { return strings.ToLower(strings.Replace(r, ".:", ":", 1)) }
	return norm(strings.TrimSuffix(a, ".")) == norm(strings.TrimSuffix(b, "."))
}

// Policy is sandbox name's allow-list.
func Policy(ctx context.Context, e Engine, name string) ([]string, error) {
	n, err := sandboxNetwork(ctx, e, name)
	if err != nil {
		return nil, err
	}
	return splitRules(n.Options[OptEgressAllow]), nil
}

// PolicyChange edits an allow-list: Remove, then Add; with Replace, Set
// is the whole new list instead (empty: deny everything). Rules may name
// @presets.
type PolicyChange struct {
	Add, Remove, Set []string
	Replace          bool
}

// PolicyResult is the allow-list the engine stored, and the removed
// rules it kept because they are credential hosts (--cred).
type PolicyResult struct {
	Allow, Kept []string
}

// expandPolicy is ExpandRules for a policy change, which can't read the
// image: @image is refused.
func expandPolicy(rules []string) ([]string, error) {
	out, err := ExpandRules(rules)
	if err != nil {
		return nil, err
	}
	if slices.Contains(out, ImageRule) {
		return nil, errImageRuleInPolicy
	}
	return out, nil
}

// UpdatePolicy changes sandbox name's allow-list while it runs: the
// engine's proxy applies it to new connections (open ones keep going).
// The list is read, changed and written whole: two changes at once can
// lose one.
func UpdatePolicy(ctx context.Context, e Engine, name string, c PolicyChange) (PolicyResult, error) {
	var res PolicyResult
	n, err := sandboxNetwork(ctx, e, name)
	if err != nil {
		return res, err
	}
	rules := splitRules(n.Options[OptEgressAllow])
	if c.Replace {
		if rules, err = expandPolicy(c.Set); err != nil {
			return res, err
		}
	}
	var removed []string
	for _, spec := range c.Remove {
		for _, r := range splitRules(spec) {
			hosts, err := expandPolicy([]string{r})
			if err != nil {
				return res, err
			}
			found := false
			for _, h := range hosts {
				if i := slices.IndexFunc(rules, func(x string) bool { return sameRule(x, h) }); i >= 0 {
					rules, found = slices.Delete(rules, i, i+1), true
					removed = append(removed, h)
				}
			}
			if !found { // a preset with some hosts gone is fine; nothing of it is not
				return res, fmt.Errorf("%s is not on sandbox %s's allow-list", r, name)
			}
		}
	}
	add, err := expandPolicy(c.Add)
	if err != nil {
		return res, err
	}
	for _, r := range add {
		if !slices.ContainsFunc(rules, func(x string) bool { return sameRule(x, r) }) {
			rules = append(rules, r)
		}
	}
	a, err := apiOf(e, "updating a sandbox's allow-list")
	if err != nil {
		return res, err
	}
	stored, err := a.SetEgressPolicy(ctx, n.Name, strings.Join(rules, ","))
	if err != nil {
		return res, err
	}
	res.Allow = splitRules(stored)
	for _, r := range removed {
		if slices.ContainsFunc(res.Allow, func(x string) bool { return sameRule(x, r) }) {
			res.Kept = append(res.Kept, r)
		}
	}
	return res, nil
}

// Decisions calls each for sandbox name's last tail proxy decisions.
func Decisions(ctx context.Context, e Engine, name string, tail int, each func(Decision) error) error {
	n, err := sandboxNetwork(ctx, e, name)
	if err != nil {
		return err
	}
	a, err := apiOf(e, "sandbox logs")
	if err != nil {
		return err
	}
	return a.EgressLog(ctx, n.Name, tail, false, each)
}
