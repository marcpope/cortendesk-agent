package commands

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/marcpope/cortendesk-agent/internal/api"
)

func TestRecordUpdateFailurePreservesOtherResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "commands.json")
	s := OpenStore(path, quiet)
	prior := Pending{ID: "other", Result: api.CommandResult{Status: api.StatusSucceeded, Output: "keep"}}
	s.AddPending("cmd", api.CommandResult{Status: api.StatusFailed, Error: "earlier"})
	s.AddPending(prior.ID, prior.Result)
	s = OpenStore(path, quiet)
	now := time.Unix(1700000000, 0).UTC()
	s.Now = func() time.Time { return now }
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := s.RecordUpdateFailure("bad", "cmd", "failed to start"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s = OpenStore(path, quiet)
	want := []Pending{prior, {ID: "cmd", Result: api.CommandResult{Status: api.StatusFailed, Error: "failed to start"}}}
	if got := s.Pending(); !slices.Equal(got, want) {
		t.Fatalf("reopened pending: %+v", got)
	}
	s.Now = func() time.Time { return now.Add(24*time.Hour - time.Nanosecond) }
	if !s.IsBad("bad") || s.IsBad("other") {
		t.Fatal("wrong refusal before expiry")
	}
	s.Now = func() time.Time { return now.Add(24 * time.Hour) }
	if s.IsBad("bad") {
		t.Fatal("refusal did not expire at 24 hours")
	}
}

func TestRecordUpdateFailureReturnsCreateError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "commands.json")
	s := OpenStore(path, quiet)
	if err := s.RecordUpdateFailure("bad", "", "failed"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory: got %v", err)
	}
	if !s.IsBad("bad") || len(s.Pending()) != 0 {
		t.Fatal("expected only an in-memory refusal")
	}
}
