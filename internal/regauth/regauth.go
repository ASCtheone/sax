// Package regauth reads and writes registry logins the way the docker CLI
// keeps them: <config>/config.json "auths", plus credential helpers
// ("credsStore", "credHelpers"). sax cmm sends them with each pull, and
// sax cm login saves them, so no docker CLI is needed.
package regauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moby/moby/api/types/registry"
)

// HubKey is the key the docker CLI files Docker Hub's login under.
const HubKey = "https://index.docker.io/v1/"

// ConfigDir is the docker config directory: $DOCKER_CONFIG, else
// ~/.docker. Under sudo that is root's; run sax cm login as the user that
// runs the project (sudo for a system unit).
func ConfigDir() (string, error) {
	if d := os.Getenv("DOCKER_CONFIG"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("docker config dir: %w", err)
	}
	return filepath.Join(home, ".docker"), nil
}

// PullAuthFunc is Store.PullAuth on the default config directory, for
// cmm.Runner.Auth; nil when there is no home to find it in.
func PullAuthFunc() func(ref string) (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return nil
	}
	return Store{Dir: dir}.PullAuth
}

// Store is a docker config directory and the way to reach its helpers.
type Store struct {
	Dir    string
	Helper HelperRunner // nil: run docker-credential-<name>
}

// fileAuth is one "auths" entry.
type fileAuth struct {
	Auth          string `json:"auth,omitempty"`
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	IdentityToken string `json:"identitytoken,omitempty"`
}

// config is the part of config.json about logins.
type config struct {
	Auths       map[string]fileAuth `json:"auths"`
	CredsStore  string              `json:"credsStore"`
	CredHelpers map[string]string   `json:"credHelpers"`
}

// Key is the config key for a registry given as docker login takes it:
// a host, host:port, or a URL; "" and Docker Hub's names are HubKey.
func Key(registryAddr string) string {
	h := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(registryAddr), "https://"), "http://")
	h, _, _ = strings.Cut(h, "/")
	switch strings.ToLower(h) {
	case "", "docker.io", "index.docker.io", "registry-1.docker.io":
		return HubKey
	}
	return h
}

// KeyOf is the config key for the registry an image reference names:
// nginx and library/nginx are on Docker Hub, ghcr.io/a/b is on ghcr.io.
func KeyOf(ref string) string {
	first, _, found := strings.Cut(ref, "/")
	if !found || !(strings.ContainsAny(first, ".:") || first == "localhost") {
		return HubKey
	}
	return Key(first)
}

// helperFor is the credential helper for key, "" for none.
func (c config) helperFor(key string) string {
	if h := c.CredHelpers[key]; h != "" {
		return h
	}
	return c.CredsStore
}

// fileEntry finds key in auths, also under a URL form of it.
func (c config) fileEntry(key string) (fileAuth, bool) {
	if a, ok := c.Auths[key]; ok {
		return a, true
	}
	for k, a := range c.Auths {
		if Key(k) == Key(key) {
			return a, true
		}
	}
	return fileAuth{}, false
}

func (s Store) path() string { return filepath.Join(s.Dir, "config.json") }

// read loads config.json; a missing file is an empty config.
func (s Store) read() (config, error) {
	var c config
	b, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(strings.TrimSpace(string(b))) == 0) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", s.path(), err)
	}
	return c, nil
}

// Lookup is the saved login for key; ok is false when there is none.
func (s Store) Lookup(key string) (a registry.AuthConfig, ok bool, err error) {
	c, err := s.read()
	if err != nil {
		return a, false, err
	}
	if h := c.helperFor(key); h != "" {
		a, ok, err = s.helperGet(h, key)
		if err != nil || ok {
			return a, ok, err
		}
	}
	e, found := c.fileEntry(key)
	if !found || (e.Auth == "" && e.IdentityToken == "" && e.Username == "") {
		return a, false, nil
	}
	a = registry.AuthConfig{Auth: e.Auth, Username: e.Username, Password: e.Password,
		IdentityToken: e.IdentityToken, ServerAddress: key}
	if a.Username == "" && a.Auth != "" {
		raw, err := base64.StdEncoding.DecodeString(a.Auth)
		if err != nil {
			return registry.AuthConfig{}, false, fmt.Errorf("%s: auths[%q]: auth is not base64", s.path(), key)
		}
		a.Username, a.Password, _ = strings.Cut(string(raw), ":")
		a.Auth = ""
	}
	return a, true, nil
}

// Encode is a login as the X-Registry-Auth header carries it.
func Encode(a registry.AuthConfig) (string, error) {
	b, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}

// PullAuth is the X-Registry-Auth value for pulling ref: "" when no
// login is saved for its registry.
func (s Store) PullAuth(ref string) (string, error) {
	key := KeyOf(ref)
	a, ok, err := s.Lookup(key)
	if err != nil || !ok {
		return "", err
	}
	return Encode(a)
}
