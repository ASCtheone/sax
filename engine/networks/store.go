// Package networks is the engine's network layer: Docker networks backed
// by CNI bridges, per-container network namespaces and an embedded DNS
// server. It knows nothing about containers beyond their IDs.
package networks

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asc/sax/engine/errs"
)

// Drivers of the networks the engine knows.
const (
	DriverBridge = "bridge"
	DriverHost   = "host"
	DriverNull   = "null"
)

// Predefined network names.
const (
	DefaultBridge = "bridge"
	HostNetwork   = "host"
	NoneNetwork   = "none"
)

// Network is one Docker network.
type Network struct {
	ID, Name, Driver string
	Created          time.Time
	Subnet           netip.Prefix
	Gateway          netip.Addr
	IPRange          netip.Prefix
	UserSubnet       bool   // the subnet was configured: static IPs allowed
	Bridge           string // Linux bridge interface
	Internal         bool
	Attachable       bool
	Labels, Options  map[string]string
}

// Predefined reports whether n is one of bridge, host and none.
func (n Network) Predefined() bool {
	return n.Name == DefaultBridge || n.Name == HostNetwork || n.Name == NoneNetwork
}

// The bridge options sax honours, as Docker names them.
const (
	OptMasquerade = "com.docker.network.bridge.enable_ip_masquerade"
	OptMTU        = "com.docker.network.driver.mtu"
)

// Masquerade reports whether n's traffic leaving the host is masqueraded:
// unless it is internal, or the masquerade option is false (whoever made
// it routes its subnet).
func (n Network) Masquerade() bool {
	return !n.Internal && n.Options[OptMasquerade] != "false"
}

// MTU is n's interfaces' MTU; 0: the default.
func (n Network) MTU() int {
	mtu, _ := strconv.Atoi(n.Options[OptMTU])
	return mtu
}

// checkBridgeOptions checks the bridge options sax honours.
func checkBridgeOptions(opts map[string]string) error {
	if v, ok := opts[OptMasquerade]; ok {
		if _, err := strconv.ParseBool(v); err != nil {
			return errs.Invalid(fmt.Sprintf("%s: %q isn't a boolean", OptMasquerade, v))
		}
	}
	if v, ok := opts[OptMTU]; ok {
		if mtu, err := strconv.Atoi(v); err != nil || mtu < 68 || mtu > 65535 {
			return errs.Invalid(fmt.Sprintf("%s: %q isn't an MTU (68 to 65535)", OptMTU, v))
		}
	}
	return nil
}

// Managed reports whether containers join n through CNI.
func (n Network) Managed() bool { return n.Driver == DriverBridge }

// DNS reports whether n gets the embedded DNS server: user-defined
// bridges only, as in Docker (the default bridge has no name resolution).
func (n Network) DNS() bool { return n.Managed() && n.Name != DefaultBridge }

// Store keeps networks in memory and in <dir>/<id>.json.
type Store struct {
	dir  string
	mu   sync.RWMutex
	byID map[string]Network
}

// OpenStore loads every readable network under dir.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create network store: %w", err)
	}
	s := &Store{dir: dir, byID: map[string]Network{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read network store: %w", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var n Network
		if json.Unmarshal(b, &n) == nil && n.ID != "" {
			s.byID[n.ID] = n
		}
	}
	return s, nil
}

func (s *Store) save(n Network) error {
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return fmt.Errorf("encode network: %w", err)
	}
	tmp := filepath.Join(s.dir, n.ID+".json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("write network: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, n.ID+".json")); err != nil {
		return fmt.Errorf("write network: %w", err)
	}
	return nil
}

// Add stores a new network; its name must be free.
func (s *Store) Add(n Network) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.byID {
		if o.Name == n.Name {
			return errs.Conflict(fmt.Sprintf("network with name %s already exists", n.Name))
		}
	}
	if err := s.save(n); err != nil {
		return err
	}
	s.byID[n.ID] = n
	return nil
}

// Update replaces a stored network's record (same ID and name).
func (s *Store) Update(n Network) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.byID[n.ID]
	if !ok {
		return errs.NotFound(fmt.Sprintf("network %s not found", n.ID))
	}
	if old.Name != n.Name {
		return errs.Invalid("a network's name can't change")
	}
	if err := s.save(n); err != nil {
		return err
	}
	s.byID[n.ID] = n
	return nil
}

// Get resolves a full ID, a name or a unique ID prefix (in Docker's order).
func (s *Store) Get(ref string) (Network, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if n, ok := s.byID[ref]; ok {
		return n, nil
	}
	for _, n := range s.byID {
		if n.Name == ref {
			return n, nil
		}
	}
	var found []Network
	if ref != "" {
		for id, n := range s.byID {
			if strings.HasPrefix(id, ref) {
				found = append(found, n)
			}
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Network{}, errs.NotFound(fmt.Sprintf("network %s not found", ref))
	}
	return Network{}, errs.Invalid(fmt.Sprintf("network %s is ambiguous (%d matches found based on ID prefix)", ref, len(found)))
}

// List returns all networks sorted by name.
func (s *Store) List() []Network {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Network, 0, len(s.byID))
	for _, n := range s.byID {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Remove deletes a network.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(filepath.Join(s.dir, id+".json")); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove network: %w", err)
	}
	delete(s.byID, id)
	return nil
}

func newID() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
