// Package containers is the engine's container manager: records, names
// and Docker's lifecycle rules over a Runtime (containerd in production).
package containers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/ports"
)

const recordFile = "config.json"

// State is a container's lifecycle state as Docker reports it.
type State struct {
	Status     container.ContainerState
	Pid        int
	ExitCode   int
	Error      string
	OOMKilled  bool
	StartedAt  time.Time
	FinishedAt time.Time
	Health     *container.Health // with a health check, once started
}

// Record is everything the engine keeps about one container.
type Record struct {
	ID           string
	Name         string // without the leading "/"
	Created      time.Time
	ImageID      string // target digest
	ImageName    string // containerd image name
	Platform     string
	Path         string
	Args         []string
	Config       container.Config
	HostConfig   container.HostConfig
	State        State
	RestartCount int
	Networks     map[string]Endpoint // by network name
	Ports        []ports.Mapping     // published while running
	Mounts       []Mount             // resolved at create
	ManualStop   bool                // the user stopped it: no policy restart
}

// Store keeps records in memory and in <dir>/<id>/config.json.
type Store struct {
	dir  string
	mu   sync.RWMutex
	byID map[string]Record
}

var nameRE = regexp.MustCompile(`^/?[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func validName(n string) bool { return nameRE.MatchString(n) }

// OpenStore loads every readable record under dir; broken ones are skipped.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create container store: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read container store: %w", err)
	}
	s := &Store{dir: dir, byID: map[string]Record{}}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name(), recordFile))
		if err != nil {
			continue
		}
		var r Record
		if json.Unmarshal(raw, &r) != nil || r.ID != e.Name() {
			continue
		}
		s.byID[r.ID] = r
	}
	return s, nil
}

// Dir is the container's state directory.
func (s *Store) Dir(id string) string { return filepath.Join(s.dir, id) }

// Add stores a new record; its name must be free.
func (s *Store) Add(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.nameFreeLocked(r.Name, r.ID); err != nil {
		return err
	}
	if err := s.writeLocked(r); err != nil {
		return err
	}
	s.byID[r.ID] = r
	return nil
}

// Get resolves a full ID, a name (with or without "/") or a unique ID prefix.
func (s *Store) Get(ref string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.getLocked(ref)
}

func (s *Store) getLocked(ref string) (Record, error) {
	if r, ok := s.byID[ref]; ok {
		return r, nil
	}
	name := strings.TrimPrefix(ref, "/")
	for _, r := range s.byID {
		if r.Name == name {
			return r, nil
		}
	}
	var match []Record
	if ref != "" {
		for id, r := range s.byID {
			if strings.HasPrefix(id, ref) {
				match = append(match, r)
			}
		}
	}
	switch len(match) {
	case 1:
		return match[0], nil
	case 0:
		return Record{}, errs.NotFound("No such container: " + ref)
	}
	return Record{}, errs.Invalid(fmt.Sprintf("multiple containers found with provided prefix: %s", ref))
}

// List returns every record, newest first.
func (s *Store) List() []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Record, 0, len(s.byID))
	for _, r := range s.byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}

// Update replaces the record with fn's result and persists it.
func (s *Store) Update(id string, fn func(Record) Record) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return Record{}, errs.NotFound("No such container: " + id)
	}
	next := fn(r)
	next.ID, next.Name = r.ID, r.Name
	if err := s.writeLocked(next); err != nil {
		return r, err
	}
	s.byID[id] = next
	return next, nil
}

// Rename gives the container a new, free name.
func (s *Store) Rename(id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return errs.NotFound("No such container: " + id)
	}
	name = strings.TrimPrefix(name, "/")
	if err := s.nameFreeLocked(name, id); err != nil {
		return err
	}
	r.Name = name
	if err := s.writeLocked(r); err != nil {
		return err
	}
	s.byID[id] = r
	return nil
}

// Remove forgets the record and deletes its directory.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byID, id)
	if err := os.RemoveAll(s.Dir(id)); err != nil {
		return fmt.Errorf("remove container dir: %w", err)
	}
	return nil
}

func (s *Store) nameFreeLocked(name, id string) error {
	for _, r := range s.byID {
		if r.Name == name && r.ID != id {
			return errs.Conflict(fmt.Sprintf(`Conflict. The container name "/%s" is already in use by container "%s". You have to remove (or rename) that container to be able to reuse that name.`, name, r.ID))
		}
	}
	return nil
}

func (s *Store) writeLocked(r Record) error {
	dir := s.Dir(r.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create container dir: %w", err)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode container record: %w", err)
	}
	tmp := filepath.Join(dir, recordFile+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write container record: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, recordFile)); err != nil {
		return fmt.Errorf("write container record: %w", err)
	}
	return nil
}
