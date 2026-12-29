package modules

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func testKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func testManifest() Manifest {
	return Manifest{
		Version: "v1.2.0",
		Modules: map[string]map[string]Artifact{
			"cm":     {"darwin-arm64": {URL: "https://example.com/sax-cm-darwin-arm64.tar.gz", SHA256: strings.Repeat("a", 64), Size: 10}},
			CoreName: {"linux-amd64": {URL: "https://example.com/sax-linux-amd64", SHA256: strings.Repeat("b", 64), Size: 5}},
		},
	}
}

func TestManifestSignVerify(t *testing.T) {
	pub, priv := testKey(t)
	other, _ := testKey(t)
	data, err := testManifest().Encode()
	if err != nil {
		t.Fatal(err)
	}
	sig := Sign(data, priv)

	m, err := VerifyManifest(data, sig, []ed25519.PublicKey{other, pub})
	if err != nil {
		t.Fatal(err)
	}
	a, ok := m.Lookup("cm", Platform("darwin", "arm64"))
	if !ok || a.Size != 10 || m.Version != "v1.2.0" {
		t.Errorf("Lookup = %+v, %v; version %q", a, ok, m.Version)
	}
	if _, ok := m.Lookup("cm", "linux-amd64"); ok {
		t.Error("found a platform the manifest lacks")
	}
	if got := m.Names(); strings.Join(got, ",") != "cm,core" {
		t.Errorf("Names = %v", got)
	}

	// tampered data, wrong key, junk signatures
	tampered := []byte(strings.Replace(string(data), "v1.2.0", "v1.2.1", 1))
	cases := map[string]struct {
		data, sig []byte
		keys      []ed25519.PublicKey
	}{
		"tampered":   {tampered, sig, []ed25519.PublicKey{pub}},
		"wrong key":  {data, sig, []ed25519.PublicKey{other}},
		"no keys":    {data, sig, nil},
		"not base64": {data, []byte("!!!"), []ed25519.PublicKey{pub}},
		"short sig":  {data, []byte(base64.StdEncoding.EncodeToString([]byte("abc"))), []ed25519.PublicKey{pub}},
		"short key":  {data, sig, []ed25519.PublicKey{pub[:10]}},
	}
	for name, c := range cases {
		if _, err := VerifyManifest(c.data, c.sig, c.keys); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: err = %v, want ErrBadSignature", name, err)
		}
	}
}

func TestVerifyManifestRejectsSignedJunk(t *testing.T) {
	pub, priv := testKey(t)
	for name, data := range map[string]string{
		"not json":      "hello",
		"unknown field": `{"version":"v1","modules":{},"extra":1}`,
		"invalid":       `{"version":"","modules":{}}`,
	} {
		if _, err := VerifyManifest([]byte(data), Sign([]byte(data), priv), []ed25519.PublicKey{pub}); err == nil || errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: err = %v, want a decode/validate error", name, err)
		}
	}
}

func TestManifestValidate(t *testing.T) {
	good := testManifest()
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	mutate := func(f func(*Manifest)) Manifest {
		m := testManifest()
		f(&m)
		return m
	}
	set := func(field string, v any) Manifest {
		return mutate(func(m *Manifest) {
			a := m.Modules["cm"]["darwin-arm64"]
			switch field {
			case "url":
				a.URL = v.(string)
			case "sha":
				a.SHA256 = v.(string)
			case "size":
				a.Size = v.(int64)
			}
			m.Modules["cm"]["darwin-arm64"] = a
		})
	}
	bad := map[string]Manifest{
		"no version":   mutate(func(m *Manifest) { m.Version = "" }),
		"no modules":   mutate(func(m *Manifest) { m.Modules = nil }),
		"bad platform": mutate(func(m *Manifest) { m.Modules["cm"]["Darwin/arm64"] = m.Modules["cm"]["darwin-arm64"] }),
		"http url":     set("url", "http://example.com/x"),
		"short sha":    set("sha", "abc"),
		"upper sha":    set("sha", strings.Repeat("A", 64)),
		"zero size":    set("size", int64(0)),
	}
	for name, m := range bad {
		if err := m.Validate(); err == nil {
			t.Errorf("%s: validates", name)
		}
		if _, err := m.Encode(); err == nil {
			t.Errorf("%s: encodes", name)
		}
	}
}

func TestParsePublicKeys(t *testing.T) {
	pub, _ := testKey(t)
	text := "# release key\n\n" + base64.StdEncoding.EncodeToString(pub) + "\n"
	keys, err := ParsePublicKeys(text)
	if err != nil || len(keys) != 1 || !keys[0].Equal(pub) {
		t.Fatalf("ParsePublicKeys = %v, %v", keys, err)
	}
	for _, bad := range []string{"not-base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := ParsePublicKeys(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if keys, err := ParsePublicKeys("# none\n"); err != nil || len(keys) != 0 {
		t.Errorf("empty: %v, %v", keys, err)
	}
}

// A newer release's modules and fields don't stop an older sax: it skips
// what it doesn't know (sax 1.22 refused a manifest listing k).
func TestManifestFromTheFuture(t *testing.T) {
	pub, priv := testKey(t)
	data := []byte(`{"version":"v9.0.0","modules":{"cm":{"linux-amd64":{"url":"https://example.com/cm","sha256":"` +
		strings.Repeat("a", 64) + `","size":1}},"future":{"linux-amd64":{"url":"https://example.com/f","sha256":"` +
		strings.Repeat("b", 64) + `","size":2}}},"channel":"stable"}`)
	m, err := VerifyManifest(data, Sign(data, priv), []ed25519.PublicKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Lookup("cm", "linux-amd64"); !ok {
		t.Fatal("cm missing")
	}
	if _, ok := m.Lookup("future", "linux-amd64"); ok {
		t.Fatal("an unknown module is offered")
	}
}

func TestInBase(t *testing.T) {
	for name, want := range map[string]bool{"term": true, "cm": true, "vm": true, "k": false, CoreName: true, "x": false} {
		if InBase(name) != want {
			t.Errorf("InBase(%q) = %v", name, !want)
		}
	}
}
