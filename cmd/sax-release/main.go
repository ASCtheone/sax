// Command sax-release builds a release's signed module manifest, and makes
// the signing key.
//
//	sax-release keygen PRIVATE_KEY_FILE
//	    writes a new ed25519 private key (base64) to the file (mode 0600)
//	    and prints its public key, for internal/modules/release_keys.txt
//	sax-release manifest VERSION DIR
//	    writes DIR/modules.json and DIR/modules.json.sig, listing the
//	    module archives (sax-<module>-<os>-<arch>.tar.gz) and core binaries
//	    (sax-<os>-<arch>[.exe]) in DIR (modules sax 1.22 doesn't know in
//	    DIR/extra-modules.json and its .sig), and, when DIR has Mac pkgs
//	    (sax-<version>-darwin-<arch>.pkg), DIR/packages.json and its .sig
//	    listing them; the key is $SAX_RELEASE_SIGNING_KEY
//	    (base64), the download base $SAX_RELEASE_BASE (default this repo's
//	    releases)
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/asc/sax/internal/modules"
)

const usage = `usage: sax-release keygen PRIVATE_KEY_FILE
       sax-release manifest VERSION DIR`

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "sax-release:", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string, out io.Writer) error {
	switch {
	case len(args) == 2 && args[0] == "keygen":
		return keygen(args[1], out)
	case len(args) == 3 && args[0] == "manifest":
		base := getenv("SAX_RELEASE_BASE")
		if base == "" {
			base = modules.ReleaseBase
		}
		key, err := parseKey(getenv("SAX_RELEASE_SIGNING_KEY"))
		if err != nil {
			return err
		}
		return manifest(args[1], args[2], base, key, out)
	}
	return errors.New(usage)
}

func keygen(file string, out io.Writer) error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv)); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, base64.StdEncoding.EncodeToString(pub))
	return err
}

// parseKey decodes a base64 ed25519 private key or its 32-byte seed.
func parseKey(s string) (ed25519.PrivateKey, error) {
	if strings.TrimSpace(s) == "" {
		return nil, errors.New("SAX_RELEASE_SIGNING_KEY is not set")
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, errors.New("SAX_RELEASE_SIGNING_KEY isn't base64")
	}
	switch len(b) {
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(b), nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(b), nil
	}
	return nil, fmt.Errorf("SAX_RELEASE_SIGNING_KEY has %d bytes, want %d or %d", len(b), ed25519.SeedSize, ed25519.PrivateKeySize)
}

var (
	moduleFile = regexp.MustCompile(`^sax-([a-z]+)-([a-z0-9]+)-([a-z0-9]+)\.tar\.gz$`)
	coreFile   = regexp.MustCompile(`^sax-([a-z0-9]+)-([a-z0-9]+)(\.exe)?$`)
	pkgFile    = regexp.MustCompile(`^sax-([0-9][0-9A-Za-z.+-]*)-(darwin)-([a-z0-9]+)\.pkg$`)
)

// manifest lists DIR's archives for version and signs the result.
func manifest(version, dir, base string, key ed25519.PrivateKey, out io.Writer) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	m := modules.Manifest{Version: version, Modules: map[string]map[string]modules.Artifact{}}
	pkgs := modules.Manifest{Version: version, Modules: map[string]map[string]modules.Artifact{}}
	extra := modules.Manifest{Version: version, Modules: map[string]map[string]modules.Artifact{}}
	addTo := func(m modules.Manifest, name, platform, file string) error {
		a, err := artifact(filepath.Join(dir, file), base+"/download/"+version+"/"+file)
		if err != nil {
			return err
		}
		if m.Modules[name] == nil {
			m.Modules[name] = map[string]modules.Artifact{}
		}
		m.Modules[name][platform] = a
		return nil
	}
	add := func(name, platform, file string) error { return addTo(m, name, platform, file) }
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		f := e.Name()
		if g := moduleFile.FindStringSubmatch(f); g != nil && modules.Known(g[1]) {
			to := m
			if !modules.InBase(g[1]) {
				to = extra // sax 1.22 and older refuse a modules.json listing it
			}
			if err := addTo(to, g[1], modules.Platform(g[2], g[3]), f); err != nil {
				return err
			}
		} else if g := coreFile.FindStringSubmatch(f); g != nil && !modules.Known(g[1]) {
			if err := add(modules.CoreName, modules.Platform(g[1], g[2]), f); err != nil {
				return err
			}
		} else if g := pkgFile.FindStringSubmatch(f); g != nil && g[1] == strings.TrimPrefix(version, "v") {
			if err := addTo(pkgs, modules.PkgName, modules.Platform(g[2], g[3]), f); err != nil {
				return err
			}
		}
	}
	if err := writeSigned(dir, modules.ManifestName, modules.SignatureName, m, key, out); err != nil {
		return err
	}
	if len(extra.Modules) > 0 {
		if err := writeSigned(dir, modules.ExtraName, modules.ExtraSignatureName, extra, key, out); err != nil {
			return err
		}
	}
	if len(pkgs.Modules) == 0 {
		return nil
	}
	return writeSigned(dir, modules.PackagesName, modules.PackagesSignatureName, pkgs, key, out)
}

// writeSigned writes m to DIR/name and its signature to DIR/sigName.
func writeSigned(dir, name, sigName string, m modules.Manifest, key ed25519.PrivateKey, out io.Writer) error {
	data, err := m.Encode()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, sigName), modules.Sign(data, key), 0o644); err != nil {
		return err
	}
	for _, n := range m.Names() {
		fmt.Fprintf(out, "%s: %s: %d platforms\n", name, n, len(m.Modules[n]))
	}
	return nil
}

func artifact(path, url string) (modules.Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return modules.Artifact{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return modules.Artifact{}, err
	}
	return modules.Artifact{URL: url, SHA256: hex.EncodeToString(h.Sum(nil)), Size: n}, nil
}
