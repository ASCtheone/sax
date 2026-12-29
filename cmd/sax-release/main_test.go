package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/internal/modules"
)

func TestKeygenAndManifest(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	var out bytes.Buffer
	if err := run([]string{"keygen", keyFile}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(keyFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", st, err)
	}
	pubs, err := modules.ParsePublicKeys(out.String())
	if err != nil || len(pubs) != 1 {
		t.Fatalf("public key %q: %v", out.String(), err)
	}
	if err := run([]string{"keygen", keyFile}, nil, &out); err == nil {
		t.Error("keygen overwrote a key")
	}
	priv, _ := os.ReadFile(keyFile)

	rel := filepath.Join(dir, "release")
	if err := os.Mkdir(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	for f, body := range map[string]string{
		"sax-cm-darwin-arm64.tar.gz":    "cm",
		"sax-term-linux-amd64.tar.gz":   "term",
		"sax-k-linux-amd64.tar.gz":      "k",
		"sax-darwin-arm64":              "core",
		"sax-windows-amd64.exe":         "core.exe",
		"sax-1.2.0-darwin-arm64.pkg":    "pkg",
		"sax-1.1.0-darwin-amd64.pkg":    "an older pkg",
		"ss-darwin-arm64":               "not listed",
		"sax-docker-linux-amd64.tar.gz": "not a module",
		"SHA256SUMS":                    "x",
	} {
		if err := os.WriteFile(filepath.Join(rel, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{"SAX_RELEASE_SIGNING_KEY": string(priv), "SAX_RELEASE_BASE": "https://example.com/r"}
	out.Reset()
	if err := run([]string{"manifest", "v1.2.0", rel}, func(k string) string { return env[k] }, &out); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(rel, modules.ManifestName))
	sig, _ := os.ReadFile(filepath.Join(rel, modules.SignatureName))
	m, err := modules.VerifyManifest(data, sig, pubs)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(m.Names(), ","); got != "cm,core,term" {
		t.Errorf("modules = %s", got)
	}
	// sax 1.22 and older refuse any name or field they don't know
	var old struct {
		Version string                     `json:"version"`
		Modules map[string]json.RawMessage `json:"modules"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&old); err != nil {
		t.Fatalf("modules.json unreadable to sax 1.22: %v", err)
	}
	for name := range old.Modules {
		if !modules.InBase(name) {
			t.Errorf("modules.json lists %q, which sax 1.22 refuses", name)
		}
	}
	data, _ = os.ReadFile(filepath.Join(rel, modules.ExtraName))
	sig, _ = os.ReadFile(filepath.Join(rel, modules.ExtraSignatureName))
	extra, err := modules.VerifyManifest(data, sig, pubs)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(extra.Names(), ","); got != "k" || extra.Version != "v1.2.0" {
		t.Errorf("extra modules = %s %s", got, extra.Version)
	}
	a, ok := m.Lookup("cm", "darwin-arm64")
	if !ok || a.URL != "https://example.com/r/download/v1.2.0/sax-cm-darwin-arm64.tar.gz" || a.Size != 2 {
		t.Errorf("cm = %+v", a)
	}
	if _, ok := m.Lookup(modules.CoreName, "windows-amd64"); !ok {
		t.Error("no windows core")
	}

	data, _ = os.ReadFile(filepath.Join(rel, modules.PackagesName))
	sig, _ = os.ReadFile(filepath.Join(rel, modules.PackagesSignatureName))
	pkgs, err := modules.VerifyManifest(data, sig, pubs)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pkgs.Names(), ","); got != "pkg" || len(pkgs.Modules["pkg"]) != 1 {
		t.Errorf("packages = %s %v", got, pkgs.Modules)
	}
	a, ok = pkgs.Lookup(modules.PkgName, "darwin-arm64")
	if !ok || a.URL != "https://example.com/r/download/v1.2.0/sax-1.2.0-darwin-arm64.pkg" || a.Size != 3 {
		t.Errorf("pkg = %+v", a)
	}
}

func TestManifestWithoutPkgs(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	rel := t.TempDir()
	if err := os.WriteFile(filepath.Join(rel, "sax-linux-amd64"), []byte("core"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := manifest("v1.2.0", rel, "https://example.com/r", priv, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rel, modules.PackagesName)); !os.IsNotExist(err) {
		t.Errorf("packages.json without pkgs: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rel, modules.ExtraName)); !os.IsNotExist(err) {
		t.Errorf("extra-modules.json without extra modules: %v", err)
	}
}

func TestParseKey(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	for _, s := range []string{base64.StdEncoding.EncodeToString(priv), base64.StdEncoding.EncodeToString(priv.Seed()) + "\n"} {
		k, err := parseKey(s)
		if err != nil || !k.Equal(priv) {
			t.Errorf("parseKey: %v", err)
		}
	}
	for _, bad := range []string{"", "!!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := parseKey(bad); err == nil {
			t.Errorf("parseKey(%q) accepted", bad)
		}
	}
}

func TestRunUsage(t *testing.T) {
	var out bytes.Buffer
	if err := run(nil, nil, &out); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("err = %v", err)
	}
	if err := run([]string{"manifest", "v1", t.TempDir()}, func(string) string { return "" }, &out); err == nil {
		t.Error("signed without a key")
	}
}
