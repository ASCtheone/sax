package sandbox

import (
	"fmt"
	"slices"
	"strings"
)

// Presets are allow-lists for common tools, used as @name in a rule list
// (or --allow-preset name). They name the hosts each tool's own docs
// give; a mirror or private registry needs its own rule.
var Presets = map[string][]string{
	"npm":       {"registry.npmjs.org", "registry.yarnpkg.com"},
	"pypi":      {"pypi.org", "files.pythonhosted.org"},
	"go":        {"proxy.golang.org", "sum.golang.org", "storage.googleapis.com"},
	"crates":    {"crates.io", "index.crates.io", "static.crates.io"},
	"rubygems":  {"rubygems.org", "index.rubygems.org"},
	"maven":     {"repo.maven.apache.org", "repo1.maven.org"},
	"nuget":     {"api.nuget.org", "globalcdn.nuget.org"},
	"packagist": {"repo.packagist.org", "packagist.org", "getcomposer.org"},
	// Deno's own modules and JSR (its npm: imports take @npm too)
	"deno":      {"deno.land", "dl.deno.land", "jsr.io", "npm.jsr.io"},
	"github":    {"github.com", "api.github.com", "codeload.github.com", "*.githubusercontent.com", "ghcr.io", "pkg-containers.githubusercontent.com"},
	"gitlab":    {"gitlab.com", "registry.gitlab.com"},
	"alpine":    {"dl-cdn.alpinelinux.org"},
	"debian":    {"deb.debian.org", "security.debian.org"},
	"ubuntu":    {"archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com"},
	"anthropic": {"api.anthropic.com"},
	// Claude Code: the API, and the platform it checks it can reach
	"claude": {"api.anthropic.com", "platform.claude.com"},
	// the Gemini CLI: the API, and Google sign-in
	"google": {"generativelanguage.googleapis.com", "cloudcode-pa.googleapis.com", "oauth2.googleapis.com", "accounts.google.com"},
	// the Copilot CLI: its API hosts, and GitHub sign-in
	"copilot": {"*.githubcopilot.com", "copilot-proxy.githubusercontent.com", "api.github.com", "github.com"},
	"openai":  {"api.openai.com"},
}

// PresetNames lists the presets, sorted.
func PresetNames() string {
	names := make([]string, 0, len(Presets))
	for n := range Presets {
		names = append(names, n)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// PresetRules turns --allow-preset values (each may be a comma list)
// into @name rules.
func PresetRules(values []string) []string {
	var out []string
	for _, v := range values {
		for _, n := range strings.Split(v, ",") {
			if n = strings.TrimSpace(n); n != "" {
				out = append(out, "@"+n)
			}
		}
	}
	return out
}

// ExpandRules splits rules (each may be a comma list) and replaces each
// @preset with its hosts, dropping repeats.
func ExpandRules(rules []string) ([]string, error) {
	var out []string
	add := func(r string) {
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	for _, r := range rules {
		for _, f := range strings.Split(r, ",") {
			f = strings.TrimSpace(f)
			if f == "" {
				continue
			}
			if !strings.HasPrefix(f, "@") {
				add(f)
				continue
			}
			if strings.ToLower(f) == ImageRule { // Run reads it from the image
				add(ImageRule)
				continue
			}
			hosts, ok := Presets[strings.ToLower(f[1:])]
			if !ok {
				return nil, fmt.Errorf("no preset %s: there are %s", f, PresetNames())
			}
			for _, h := range hosts {
				add(h)
			}
		}
	}
	return out, nil
}
