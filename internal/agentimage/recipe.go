// Package agentimage turns a recipe (sax-image.yaml: a base, a
// version-manager style, and the languages, tools and agent CLIs to
// install) into a Dockerfile for an agent image: an OCI image that runs as
// a microVM sandbox (sax cm sandbox run --vm).
package agentimage

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// RecipeFile is the recipe's usual file name.
const RecipeFile = "sax-image.yaml"

// ImagePrefix is where a recipe's image is tagged: sax-agent/<name>.
const ImagePrefix = "sax-agent/"

// Style is how language versions are managed in the image.
type Style string

const (
	// Native uses each language's own manager: nvm, uv, rustup, Go's
	// tarball.
	Native Style = "native"
	// Mise manages every language with mise.
	Mise Style = "mise"
	// NativePyenv is Native with pyenv for Python.
	NativePyenv Style = "native-pyenv"
)

// Styles are the version-manager styles, in the order the builder offers
// them.
var Styles = []Style{Native, Mise, NativePyenv}

// Base is an image's distribution.
type Base string

const (
	Debian13 Base = "debian-13"
	Ubuntu24 Base = "ubuntu-24.04"
)

// Bases are the distributions an image can start from.
var Bases = []Base{Debian13, Ubuntu24}

// baseImages are the bases' images.
var baseImages = map[Base]string{
	Debian13: "debian:trixie-slim",
	Ubuntu24: "ubuntu:24.04",
}

// Recipe is what goes into an agent image.
type Recipe struct {
	Name      string            `yaml:"name" json:"name"`
	Base      Base              `yaml:"base,omitempty" json:"base"`
	Versions  Style             `yaml:"versions,omitempty" json:"versions"`
	Languages map[string]string `yaml:"languages,omitempty" json:"languages,omitempty"`
	Tools     []string          `yaml:"tools,omitempty" json:"tools,omitempty"`
	Agents    []string          `yaml:"agents,omitempty" json:"agents,omitempty"`
	Sudo      bool              `yaml:"sudo,omitempty" json:"sudo,omitempty"`
}

var (
	nameRe    = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)
	versionRe = regexp.MustCompile(`^(?:lts|latest|[0-9][0-9A-Za-z.+-]{0,30})$`)
)

// ParseRecipe reads a recipe, with the defaults filled in, and checks it.
// Unknown fields are errors: a typo mustn't silently drop a choice.
func ParseRecipe(data []byte) (Recipe, error) {
	var r Recipe
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&r); err != nil {
		return Recipe{}, fmt.Errorf("recipe: %w", err)
	}
	r = r.WithDefaults()
	if err := r.Validate(); err != nil {
		return Recipe{}, err
	}
	return r, nil
}

// WithDefaults is r with the base and style filled in when empty, and
// empty language versions as the language's default.
func (r Recipe) WithDefaults() Recipe {
	out := r
	if out.Base == "" {
		out.Base = Debian13
	}
	if out.Versions == "" {
		out.Versions = Native
	}
	if len(r.Languages) > 0 {
		out.Languages = make(map[string]string, len(r.Languages))
		for name, v := range r.Languages {
			if v == "" {
				if c, ok := Lookup(name); ok {
					v = c.Default
				}
			}
			out.Languages[name] = v
		}
	}
	out.Tools = append([]string(nil), r.Tools...)
	out.Agents = append([]string(nil), r.Agents...)
	return out
}

// Validate checks every field: values reach shell commands in the
// Dockerfile, so they must match their patterns exactly.
func (r Recipe) Validate() error {
	var errs []error
	if err := r.ValidateName(); err != nil {
		errs = append(errs, err)
	}
	if _, ok := baseImages[r.Base]; !ok {
		errs = append(errs, fmt.Errorf("base %q: one of %s", r.Base, joinStrings(Bases)))
	}
	if !validStyle(r.Versions) {
		errs = append(errs, fmt.Errorf("versions %q: one of %s", r.Versions, joinStrings(Styles)))
	}
	for _, name := range sortedKeys(r.Languages) {
		if err := checkComponent(name, Language); err != nil {
			errs = append(errs, err)
			continue
		}
		v := r.Languages[name]
		if !versionRe.MatchString(v) {
			errs = append(errs, fmt.Errorf("languages.%s: version %q: lts, latest or a version like 22 or 3.13.1", name, v))
		} else if c, _ := Lookup(name); c.DistroOnly && v != "lts" && v != "latest" {
			errs = append(errs, fmt.Errorf("languages.%s: version %q: it comes from the distribution's packages, so latest", name, v))
		}
	}
	errs = append(errs, checkList(r.Tools, Tool)...)
	errs = append(errs, checkList(r.Agents, Agent)...)
	if len(r.Languages)+len(r.Tools)+len(r.Agents) == 0 {
		errs = append(errs, errors.New("the recipe picks nothing: add languages, tools or agents"))
	}
	return errors.Join(errs...)
}

// ValidateName checks the recipe's name, which names its image.
func (r Recipe) ValidateName() error {
	if !nameRe.MatchString(r.Name) || len(r.Name) > 64 {
		return fmt.Errorf("name %q: use lowercase letters, digits and . _ - (at most 64)", r.Name)
	}
	return nil
}

func validStyle(s Style) bool {
	for _, v := range Styles {
		if v == s {
			return true
		}
	}
	return false
}

func checkList(names []string, kind Kind) []error {
	var errs []error
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			errs = append(errs, fmt.Errorf("%s %s is listed twice", kind, n))
			continue
		}
		seen[n] = true
		if err := checkComponent(n, kind); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func checkComponent(name string, kind Kind) error {
	c, ok := Lookup(name)
	if !ok || c.Kind != kind || c.Hidden {
		return fmt.Errorf("no %s %q: there are %s", kind, name, strings.Join(Names(kind), ", "))
	}
	return nil
}

// Image is the recipe's image reference.
func (r Recipe) Image() string { return ImagePrefix + r.Name }

// Marshal is the recipe as YAML, for sax-image.yaml.
func (r Recipe) Marshal() ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func joinStrings[T ~string](vs []T) string {
	s := make([]string, len(vs))
	for i, v := range vs {
		s[i] = string(v)
	}
	return strings.Join(s, ", ")
}
