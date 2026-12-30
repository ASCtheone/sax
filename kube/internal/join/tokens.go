// Package join is how a machine joins a sax k cluster, as kubeadm's
// bootstrap tokens: with a short-lived token and the hash of the
// cluster's CA, it gets the CA and a certificate of its own for its node,
// signed by the API server, which it uses as the agent's client and
// serving certificate.
package join

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
)

// TokenFile is the tokens, in the server's data directory.
const TokenFile = "join-tokens.json"

// DefaultTokenTTL is how long a token lasts, as kubeadm's.
const DefaultTokenTTL = 24 * time.Hour

const tokenChars = "abcdefghijklmnopqrstuvwxyz0123456789"

var tokenRE = regexp.MustCompile(`^([a-z0-9]{6})\.([a-z0-9]{16})$`)

// Token is ID.Secret.
type Token struct{ ID, Secret string }

func (t Token) String() string { return t.ID + "." + t.Secret }

// ParseToken parses ID.Secret: 6 and 16 of a-z and 0-9.
func ParseToken(s string) (Token, error) {
	m := tokenRE.FindStringSubmatch(s)
	if m == nil {
		return Token{}, errors.New("a join token is 6 and 16 letters and digits, joined by a dot (abcdef.0123456789abcdef)")
	}
	return Token{m[1], m[2]}, nil
}

// Record is a stored token: its secret's hash, never the secret.
type Record struct {
	ID         string    `json:"id"`
	SecretHash string    `json:"secretHash"`
	Expires    time.Time `json:"expires"`
	// ControlPlane tokens also join servers to the control plane, which
	// gives them the CA's key.
	ControlPlane bool `json:"controlPlane,omitempty"`
}

// Tokens is the token file at Path.
type Tokens struct {
	Path string
	Now  func() time.Time
	mu   sync.Mutex
}

// NewTokens is the tokens in dir.
func NewTokens(dir string) *Tokens {
	return &Tokens{Path: filepath.Join(dir, TokenFile), Now: time.Now}
}

func hashSecret(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(tokenChars))))
		if err != nil {
			return "", err
		}
		b[i] = tokenChars[k.Int64()]
	}
	return string(b), nil
}

// Create makes a token that lasts ttl, and drops expired ones.
func (t *Tokens) Create(ttl time.Duration) (Token, error) { return t.create(ttl, false) }

// CreateControlPlane makes a token that also joins control-plane servers.
func (t *Tokens) CreateControlPlane(ttl time.Duration) (Token, error) { return t.create(ttl, true) }

func (t *Tokens) create(ttl time.Duration, controlPlane bool) (Token, error) {
	if ttl <= 0 {
		return Token{}, fmt.Errorf("join token lifetime %s: must be more than 0", ttl)
	}
	id, err := randomString(6)
	if err != nil {
		return Token{}, err
	}
	secret, err := randomString(16)
	if err != nil {
		return Token{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	recs, err := t.load()
	if err != nil {
		return Token{}, err
	}
	recs = append(t.live(recs), Record{ID: id, SecretHash: hashSecret(secret), Expires: t.Now().Add(ttl).UTC().Truncate(time.Second),
		ControlPlane: controlPlane})
	if err := t.save(recs); err != nil {
		return Token{}, err
	}
	return Token{id, secret}, nil
}

// List is the tokens that haven't expired.
func (t *Tokens) List() ([]Record, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	recs, err := t.load()
	return t.live(recs), err
}

// Delete removes the token with id; it is whether there was one.
func (t *Tokens) Delete(id string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	recs, err := t.load()
	if err != nil {
		return false, err
	}
	kept := slices.DeleteFunc(slices.Clone(recs), func(r Record) bool { return r.ID == id })
	if len(kept) == len(recs) {
		return false, nil
	}
	return true, t.save(kept)
}

// Valid is whether tok is a token that hasn't expired.
func (t *Tokens) Valid(tok Token) bool {
	_, ok := t.find(tok)
	return ok
}

// ValidControlPlane is whether tok is a control-plane token that hasn't
// expired.
func (t *Tokens) ValidControlPlane(tok Token) bool {
	r, ok := t.find(tok)
	return ok && r.ControlPlane
}

func (t *Tokens) find(tok Token) (Record, bool) {
	recs, err := t.List()
	if err != nil {
		return Record{}, false
	}
	want := hashSecret(tok.Secret)
	var found Record
	ok := false
	for _, r := range recs {
		if r.ID == tok.ID && subtle.ConstantTimeCompare([]byte(r.SecretHash), []byte(want)) == 1 {
			found, ok = r, true
		}
	}
	return found, ok
}

func (t *Tokens) live(recs []Record) []Record {
	now := t.Now()
	return slices.DeleteFunc(slices.Clone(recs), func(r Record) bool { return !now.Before(r.Expires) })
}

func (t *Tokens) load() ([]Record, error) {
	b, err := os.ReadFile(t.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("join tokens: %w", err)
	}
	var recs []Record
	if err := json.Unmarshal(b, &recs); err != nil {
		return nil, fmt.Errorf("join tokens %s: %w", t.Path, err)
	}
	return recs, nil
}

func (t *Tokens) save(recs []Record) error {
	if recs == nil {
		recs = []Record{}
	}
	b, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.Path), 0o700); err != nil {
		return fmt.Errorf("join tokens: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(t.Path), ".tmp-tokens")
	if err != nil {
		return fmt.Errorf("join tokens: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("join tokens: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("join tokens: %w", err)
	}
	if err := os.Rename(tmp.Name(), t.Path); err != nil {
		return fmt.Errorf("join tokens: %w", err)
	}
	return nil
}
