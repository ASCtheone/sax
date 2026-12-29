package regauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/moby/moby/api/types/registry"
)

// tokenUser is the username a helper reports for an identity token.
const tokenUser = "<token>"

// HelperRunner runs docker-credential-<name> <action> with stdin and
// returns its stdout; tests replace it.
type HelperRunner func(name, action string, stdin []byte) ([]byte, error)

// helperCreds is the credential helper protocol's JSON.
type helperCreds struct {
	ServerURL string `json:"ServerURL"`
	Username  string `json:"Username"`
	Secret    string `json:"Secret"`
}

// errNotFound is a helper's answer for a registry it has nothing for.
var errNotFound = errors.New("credentials not found")

// runHelper execs the helper binary.
func runHelper(name, action string, stdin []byte) ([]byte, error) {
	bin := "docker-credential-" + name
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("credential helper %s is not installed (config.json names it)", bin)
	}
	cmd := exec.Command(path, action)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String() + " " + errOut.String())
		if strings.Contains(strings.ToLower(msg), "credentials not found") {
			return nil, errNotFound
		}
		return nil, fmt.Errorf("%s %s: %v: %s", bin, action, err, msg)
	}
	return out.Bytes(), nil
}

func (s Store) run(name, action string, stdin []byte) ([]byte, error) {
	if s.Helper != nil {
		return s.Helper(name, action, stdin)
	}
	return runHelper(name, action, stdin)
}

// helperGet asks helper name for key's login.
func (s Store) helperGet(name, key string) (registry.AuthConfig, bool, error) {
	out, err := s.run(name, "get", []byte(key))
	if errors.Is(err, errNotFound) {
		return registry.AuthConfig{}, false, nil
	}
	if err != nil {
		return registry.AuthConfig{}, false, err
	}
	var c helperCreds
	if err := json.Unmarshal(out, &c); err != nil {
		return registry.AuthConfig{}, false, fmt.Errorf("docker-credential-%s get: bad answer: %w", name, err)
	}
	if c.Username == "" && c.Secret == "" {
		return registry.AuthConfig{}, false, nil
	}
	a := registry.AuthConfig{ServerAddress: key}
	if c.Username == tokenUser {
		a.IdentityToken = c.Secret
	} else {
		a.Username, a.Password = c.Username, c.Secret
	}
	return a, true, nil
}

// helperStore saves key's login with helper name.
func (s Store) helperStore(name, key, user, secret string) error {
	b, err := json.Marshal(helperCreds{ServerURL: key, Username: user, Secret: secret})
	if err != nil {
		return err
	}
	_, err = s.run(name, "store", b)
	return err
}

// helperErase removes key's login from helper name; none saved is fine.
func (s Store) helperErase(name, key string) error {
	_, err := s.run(name, "erase", []byte(key))
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}
