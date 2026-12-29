package commands

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/marcpope/cortendesk-agent/internal/api"
)

// seenMax is how many command ids are remembered for de-duplication.
const seenMax = 200

// badVersionFor is how long an agent version that failed to update stays
// refused.
const badVersionFor = 24 * time.Hour

// Pending is a result the console has not accepted yet.
type Pending struct {
	ID     string            `json:"id"`
	Result api.CommandResult `json:"result"`
}

type storeData struct {
	Seen    []string             `json:"seen,omitempty"`
	Pending []Pending            `json:"pending,omitempty"`
	Bad     map[string]time.Time `json:"bad_versions,omitempty"`
}

// Store is commands.json next to the config: ids already run, results not
// yet delivered, and agent versions that failed to update. Safe for
// concurrent use.
type Store struct {
	path string
	log  *slog.Logger
	mu   sync.Mutex
	d    storeData
	// Now is the clock; tests replace it.
	Now func() time.Time
}

// OpenStore loads path. A missing or broken file starts empty. An empty
// path keeps everything in memory.
func OpenStore(path string, log *slog.Logger) *Store {
	s := &Store{path: path, log: log, Now: time.Now}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(b, &s.d)
		}
	}
	return s
}

// MarkSeen records id and reports whether it is new.
func (s *Store) MarkSeen(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.d.Seen, id) {
		return false
	}
	s.d.Seen = append(s.d.Seen, id)
	if over := len(s.d.Seen) - seenMax; over > 0 {
		s.d.Seen = slices.Clone(s.d.Seen[over:])
	}
	s.save()
	return true
}

func (s *Store) AddPending(id string, r api.CommandResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addPendingLocked(id, r)
	s.save()
}

func (s *Store) addPendingLocked(id string, r api.CommandResult) {
	s.d.Pending = slices.DeleteFunc(s.d.Pending, func(p Pending) bool { return p.ID == id })
	s.d.Pending = append(s.d.Pending, Pending{ID: id, Result: r})
}

func (s *Store) Pending() []Pending {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.d.Pending)
}

func (s *Store) RemovePending(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Pending = slices.DeleteFunc(s.d.Pending, func(p Pending) bool { return p.ID == id })
	s.save()
}

// MarkBad refuses version for a day.
func (s *Store) MarkBad(version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markBadLocked(version)
	s.save()
}

func (s *Store) markBadLocked(version string) {
	if s.d.Bad == nil {
		s.d.Bad = map[string]time.Time{}
	}
	s.d.Bad[version] = s.Now()
}

// RecordUpdateFailure saves the refusal and optional command result together.
// On error both remain in memory; the caller must retain the restart record.
func (s *Store) RecordUpdateFailure(version, id, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markBadLocked(version)
	if id != "" {
		s.addPendingLocked(id, api.CommandResult{Status: api.StatusFailed, Error: reason})
	}
	return s.writeLocked(true)
}

// IsBad reports whether version failed to update within the last day.
func (s *Store) IsBad(version string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.d.Bad[version]
	return ok && s.Now().Sub(at) < badVersionFor
}

func (s *Store) save() {
	if s.path == "" {
		return
	}
	if err := s.writeLocked(false); err != nil {
		s.log.Warn("could not save commands.json", "err", err)
	}
}

func (s *Store) writeLocked(syncFile bool) error {
	if s.path == "" {
		return errors.New("cannot persist commands in a memory-only store")
	}
	b, err := json.MarshalIndent(s.d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(append(b, '\n'))
	}
	if err == nil && syncFile {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, s.path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}
