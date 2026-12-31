package apiserver

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/asc/sax/kube/internal/satoken"
	"github.com/asc/sax/kube/internal/store"
)

// saKeysPrefix is where every control-plane server publishes its
// service-account public key: servers that joined before k5.4 made their
// own signing keys, and a token one signs must check on all.
const saKeysPrefix = "/sax-k/serviceaccount-keys/"

// saKeysRefresh is how often, at most, an unknown key id makes the set
// read the store again (so a forged kid can't flood it).
const saKeysRefresh = time.Second

// keySet is the public keys that verify this control plane's tokens: its
// own, and the others' as published in the store.
type keySet struct {
	st  store.KV
	own *ecdsa.PublicKey
	now func() time.Time

	mu        sync.Mutex
	keys      map[string]*ecdsa.PublicKey
	refreshed time.Time
}

func newKeySet(st store.KV, own *ecdsa.PublicKey, now func() time.Time) *keySet {
	return &keySet{st: st, own: own, now: now, keys: map[string]*ecdsa.PublicKey{satoken.KeyID(own): own}}
}

// publish puts the server's own public key in the store, unless there.
func (k *keySet) publish() error {
	der, err := x509.MarshalPKIXPublicKey(k.own)
	if err != nil {
		return fmt.Errorf("service account key: %w", err)
	}
	_, err = k.st.Create(saKeysPrefix+satoken.KeyID(k.own), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	if err != nil && !errors.Is(err, store.ErrExists) {
		return fmt.Errorf("publish the service account key: %w", err)
	}
	return nil
}

// lookup is the key with id kid, nil if none.
func (k *keySet) lookup(kid string) *ecdsa.PublicKey {
	k.mu.Lock()
	pub, ok := k.keys[kid]
	stale := k.now().Sub(k.refreshed) >= saKeysRefresh
	k.mu.Unlock()
	if ok || !stale {
		return pub
	}
	if _, err := k.all(); err != nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.keys[kid]
}

// all is every key, read from the store again, sorted by id.
func (k *keySet) all() ([]*ecdsa.PublicKey, error) {
	l, err := k.st.List(saKeysPrefix, store.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("service account keys: %w", err)
	}
	keys := map[string]*ecdsa.PublicKey{satoken.KeyID(k.own): k.own}
	for _, kv := range l.Items {
		if pub := parsePublicKey(kv.Value); pub != nil && satoken.KeyID(pub) == strings.TrimPrefix(kv.Key, saKeysPrefix) {
			keys[satoken.KeyID(pub)] = pub
		}
	}
	k.mu.Lock()
	k.keys, k.refreshed = keys, k.now()
	k.mu.Unlock()
	ids := make([]string, 0, len(keys))
	for id := range keys {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]*ecdsa.PublicKey, len(ids))
	for i, id := range ids {
		out[i] = keys[id]
	}
	return out, nil
}

func parsePublicKey(b []byte) *ecdsa.PublicKey {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil
	}
	ec, _ := pub.(*ecdsa.PublicKey)
	return ec
}
