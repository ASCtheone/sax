package regauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Saved says where Save put a login.
type Saved struct {
	Helper string // the credential helper, "" when in config.json
	Path   string // config.json
}

// Save keeps a login for key: with the config's credential helper when it
// has one, else in config.json's auths (base64, not encrypted). token
// non-empty saves an identity token instead of the password.
func (s Store) Save(key, user, password, token string) (Saved, error) {
	if key == "" || (password == "" && token == "") {
		return Saved{}, errors.New("nothing to save: no registry or no secret")
	}
	c, err := s.read()
	if err != nil {
		return Saved{}, err
	}
	where := Saved{Helper: c.helperFor(key), Path: s.path()}
	if where.Helper != "" {
		u, secret := user, password
		if token != "" {
			u, secret = tokenUser, token
		}
		return where, s.helperStore(where.Helper, key, u, secret)
	}
	e := fileAuth{Auth: base64.StdEncoding.EncodeToString([]byte(user + ":" + password))}
	if token != "" {
		e = fileAuth{IdentityToken: token}
	}
	return where, s.editAuths(func(auths map[string]any) bool { auths[key] = e; return true })
}

// Remove forgets key's login, in its helper and in config.json; removed
// is false when none was saved in config.json.
func (s Store) Remove(key string) (removed bool, err error) {
	c, err := s.read()
	if err != nil {
		return false, err
	}
	if h := c.helperFor(key); h != "" {
		if err := s.helperErase(h, key); err != nil {
			return false, err
		}
	}
	err = s.editAuths(func(auths map[string]any) bool {
		for k := range auths {
			if Key(k) == Key(key) {
				delete(auths, k)
				removed = true
			}
		}
		return removed
	})
	return removed || c.helperFor(key) != "", err
}

// editAuths rewrites config.json's auths with edit, keeping every other
// field (contexts, helpers, proxies...) as it was; edit reports whether it
// changed anything, and nothing is written when it did not.
func (s Store) editAuths(edit func(map[string]any) bool) error {
	raw := map[string]any{}
	b, err := os.ReadFile(s.path())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(strings.TrimSpace(string(b))) > 0 {
		if err := json.Unmarshal(b, &raw); err != nil {
			return fmt.Errorf("%s: %w", s.path(), err)
		}
	}
	auths, _ := raw["auths"].(map[string]any)
	next := make(map[string]any, len(auths)+1)
	for k, v := range auths {
		next[k] = v
	}
	if !edit(next) {
		return nil
	}
	out := make(map[string]any, len(raw)+1)
	for k, v := range raw {
		out[k] = v
	}
	out["auths"] = next
	enc, err := json.MarshalIndent(out, "", "\t")
	if err != nil {
		return err
	}
	return writeAtomic(s.path(), append(enc, '\n'))
}

// writeAtomic writes path (mode 0600) through a temporary file.
func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".config-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // a no-op after the rename
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
