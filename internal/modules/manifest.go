package modules

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ManifestName and SignatureName are the release files that say what each
// module's archive is: modules.json, and its ed25519 signature
// (base64) in modules.json.sig.
const (
	ManifestName  = "modules.json"
	SignatureName = "modules.json.sig"
)

// CoreName is the core's entry in a manifest: the sax binary itself, for
// self-update.
const CoreName = "core"

// PackagesName and PackagesSignatureName are the release files that list
// the Mac pkgs, signed as modules.json is. They're apart from modules.json
// because sax 1.16 and older refuse a modules.json with names they don't
// know.
const (
	PackagesName          = "packages.json"
	PackagesSignatureName = "packages.json.sig"
)

// ExtraName and ExtraSignatureName are the release files that list the
// modules sax 1.22 and older don't know (k, and any newer), signed as
// modules.json is: those releases refuse a modules.json with a name or a
// field they don't know, which would stop them updating.
const (
	ExtraName          = "extra-modules.json"
	ExtraSignatureName = "extra-modules.json.sig"
)

// baseNames are the names modules.json may list: what sax 1.22 and older
// know.
var baseNames = map[string]bool{CoreName: true, "term": true, "cm": true, "vm": true}

// InBase reports whether modules.json may list name; other modules go in
// extra-modules.json.
func InBase(name string) bool { return baseNames[name] }

// PkgName is the Mac pkg's entry in packages.json: a core installed from
// the pkg updates by installing the new one.
const PkgName = "pkg"

// Manifest lists a release's archives: Modules[name][platform], where
// platform is "GOOS-GOARCH" and name is a module or CoreName.
type Manifest struct {
	Version string                         `json:"version"`
	Modules map[string]map[string]Artifact `json:"modules"`
}

// Artifact is one downloadable file of a release.
type Artifact struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

var (
	versionRe  = regexp.MustCompile(`^v[0-9][0-9A-Za-z.+-]*$`)
	sha256Hex  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	platformRe = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)
)

// Platform is the manifest key of goos/goarch.
func Platform(goos, goarch string) string { return goos + "-" + goarch }

// Lookup is module name's artifact for platform.
func (m Manifest) Lookup(name, platform string) (Artifact, bool) {
	a, ok := m.Modules[name][platform]
	return a, ok
}

// Validate checks a manifest is complete and well formed: a version, and
// for every artifact an https URL, a sha256 and a size.
func (m Manifest) Validate() error {
	if !ValidVersion(m.Version) {
		return fmt.Errorf("manifest has a bad version %q", m.Version)
	}
	if len(m.Modules) == 0 {
		return errors.New("manifest lists no modules")
	}
	for name, platforms := range m.Modules {
		if name != CoreName && name != PkgName && !Known(name) {
			return fmt.Errorf("manifest lists unknown module %q", name)
		}
		for p, a := range platforms {
			if !platformRe.MatchString(p) {
				return fmt.Errorf("%s: bad platform %q", name, p)
			}
			if !strings.HasPrefix(a.URL, "https://") {
				return fmt.Errorf("%s %s: URL %q isn't https", name, p, a.URL)
			}
			if !sha256Hex.MatchString(a.SHA256) {
				return fmt.Errorf("%s %s: bad sha256 %q", name, p, a.SHA256)
			}
			if a.Size <= 0 {
				return fmt.Errorf("%s %s: bad size %d", name, p, a.Size)
			}
		}
	}
	return nil
}

// Encode is the manifest's canonical JSON: what gets signed.
func (m Manifest) Encode() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Sign is the base64 ed25519 signature of data.
func Sign(data []byte, key ed25519.PrivateKey) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, data)) + "\n")
}

// ErrBadSignature is a manifest whose signature doesn't verify with any
// trusted key.
var ErrBadSignature = errors.New("modules.json: signature doesn't verify")

// VerifyManifest checks sig (base64) over data with the trusted keys and
// decodes the manifest. Nothing in data is used before it verifies. Fields
// and modules this sax doesn't know (a newer release's) are left out.
func VerifyManifest(data, sig []byte, trusted []ed25519.PublicKey) (Manifest, error) {
	raw, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(sig)))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return Manifest{}, ErrBadSignature
	}
	ok := false
	for _, k := range trusted {
		if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, data, raw) {
			ok = true
			break
		}
	}
	if !ok {
		return Manifest{}, ErrBadSignature
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("modules.json: %w", err)
	}
	for name := range m.Modules {
		if name != CoreName && name != PkgName && !Known(name) {
			delete(m.Modules, name)
		}
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, fmt.Errorf("modules.json: %w", err)
	}
	return m, nil
}

// ParsePublicKeys decodes base64 ed25519 public keys, one per line;
// blank lines and # comments are skipped.
func ParsePublicKeys(text string) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(line)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("bad public key %q", line)
		}
		keys = append(keys, ed25519.PublicKey(b))
	}
	return keys, nil
}

// Names is the manifest's module names, sorted.
func (m Manifest) Names() []string {
	names := make([]string, 0, len(m.Modules))
	for n := range m.Modules {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ValidVersion reports whether v is a release version sax keeps modules
// under: v1.2.3 and the like, never a path.
func ValidVersion(v string) bool {
	return versionRe.MatchString(v) && !strings.Contains(v, "..")
}
