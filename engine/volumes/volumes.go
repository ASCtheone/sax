// Package volumes stores named volumes of the local driver: a directory
// <dir>/<name>/_data and its metadata in <dir>/<name>/volume.json. Which
// containers use a volume is the containers package's business.
package volumes

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/asc/sax/engine/errs"
)

const (
	// Driver is the only volume driver.
	Driver = "local"
	// AnonymousLabel marks volumes created without a name (Docker's label).
	AnonymousLabel = "com.docker.volume.anonymous"
	metaFile       = "volume.json"
	dataDir        = "_data"
)

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)

// Volume is one named volume.
type Volume struct {
	Name    string            `json:"name"`
	Created time.Time         `json:"created"`
	Labels  map[string]string `json:"labels,omitempty"`
	Options map[string]string `json:"options,omitempty"`
}

// Anonymous reports whether the volume was created without a name.
func (v Volume) Anonymous() bool {
	_, ok := v.Labels[AnonymousLabel]
	return ok
}

// Store keeps the volumes of one engine.
type Store struct {
	dir  string
	now  func() time.Time
	mu   sync.Mutex
	vols map[string]Volume
	busy map[string]string // volume: the operation that claimed it
}

// Open loads the volumes under dir, creating it if needed.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o701); err != nil {
		return nil, fmt.Errorf("create volumes dir: %w", err)
	}
	s := &Store{dir: dir, now: time.Now, vols: map[string]Volume{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read volumes dir: %w", err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), metaFile))
		if err != nil {
			continue // not a volume, or an interrupted create
		}
		var v Volume
		if err := json.Unmarshal(b, &v); err != nil || v.Name != e.Name() {
			continue
		}
		if err := recoverSwap(filepath.Join(dir, v.Name)); err != nil {
			return nil, fmt.Errorf("volume %s: %w", v.Name, err)
		}
		s.vols[v.Name] = v
	}
	return s, nil
}

// Path is the directory containers mount for name.
func (s *Store) Path(name string) string { return filepath.Join(s.dir, name, dataDir) }

// Create makes a volume; "" makes an anonymous one with a random name. An
// existing name returns that volume unchanged, as Docker does.
func (s *Store) Create(name string, labels, opts map[string]string) (Volume, error) {
	if len(opts) > 0 {
		return Volume{}, errs.Invalid("volume driver options are not supported by sax yet")
	}
	if name == "" {
		name = randomName()
		labels = withLabel(labels, AnonymousLabel, "")
	} else if !validName.MatchString(name) {
		return Volume{}, errs.Invalid(fmt.Sprintf("create %s: %q includes invalid characters for a local volume name, only \"[a-zA-Z0-9][a-zA-Z0-9_.-]\" are allowed. If you intended to pass a host directory, use absolute path", name, name))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.vols[name]; ok {
		return v, nil
	}
	v := Volume{Name: name, Created: s.now().UTC(), Labels: labels}
	if err := os.MkdirAll(s.Path(name), 0o755); err != nil {
		return Volume{}, fmt.Errorf("create volume %s: %w", name, err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return Volume{}, fmt.Errorf("encode volume %s: %w", name, err)
	}
	if err := writeAtomic(filepath.Join(s.dir, name, metaFile), b); err != nil {
		_ = os.RemoveAll(filepath.Join(s.dir, name))
		return Volume{}, fmt.Errorf("create volume %s: %w", name, err)
	}
	s.vols[name] = v
	return v, nil
}

// Get finds a volume by name.
func (s *Store) Get(name string) (Volume, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.vols[name]
	if !ok {
		return Volume{}, errs.NotFound(fmt.Sprintf("get %s: no such volume", name))
	}
	return v, nil
}

// List returns every volume, by name.
func (s *Store) List() []Volume {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Volume, 0, len(s.vols))
	for _, v := range s.vols {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Remove deletes a volume and its data. The caller checks it is unused.
func (s *Store) Remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.vols[name]; !ok {
		return errs.NotFound(fmt.Sprintf("get %s: no such volume", name))
	}
	if op, ok := s.busy[name]; ok {
		return errs.Conflict(fmt.Sprintf("remove %s: volume is being %s", name, op))
	}
	// drop the metadata first: a failed data removal leaves no half volume
	if err := os.Remove(filepath.Join(s.dir, name, metaFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove volume %s: %w", name, err)
	}
	delete(s.vols, name)
	if err := os.RemoveAll(filepath.Join(s.dir, name)); err != nil {
		return fmt.Errorf("remove volume %s data: %w", name, err)
	}
	return nil
}

// Size is the disk usage of a volume's data, in bytes.
func (s *Store) Size(name string) int64 {
	var n int64
	_ = filepath.WalkDir(s.Path(name), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

func randomName() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func withLabel(labels map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(labels)+1)
	for a, b := range labels {
		out[a] = b
	}
	out[k] = v
	return out
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
