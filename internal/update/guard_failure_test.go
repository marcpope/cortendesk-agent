package update

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/marcpope/cortendesk-agent/internal/api"
	"github.com/marcpope/cortendesk-agent/internal/commands"
)

func TestRestoredFailureRetry(t *testing.T) {
	for _, tc := range []struct{ status, id, wantError string }{
		{statusRolledBack, "cmd", "rolled back to old: missed report"},
		{statusPending, "cmd", "new never started; still running old"},
		{statusRolledBack, "", ""},
	} {
		t.Run(tc.status+"/id="+tc.id, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "commands.json")
			rec := record{From: "old", To: "new", Status: tc.status, CommandID: tc.id, Reason: "missed report"}
			if err := saveRecord(dir, rec); err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(recordPath(dir))
			if err != nil {
				t.Fatal(err)
			}
			start := func(s *commands.Store) {
				t.Helper()
				g := &Guard{Dir: dir, Current: rec.From, Store: s, Log: quiet}
				if g.Start() || !s.IsBad(rec.To) {
					t.Fatal("restored version must keep running and refuse the failed version")
				}
			}
			// A directory blocks the final rename even when running as root.
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			var want []commands.Pending
			if tc.id != "" {
				want = []commands.Pending{{ID: tc.id, Result: api.CommandResult{Status: api.StatusFailed, Error: tc.wantError}}}
			}
			s := commands.OpenStore(path, quiet)
			for range 2 {
				start(s)
				if got := s.Pending(); !slices.Equal(got, want) {
					t.Fatalf("in-memory pending after failed save: %+v", got)
				}
				got, err := os.ReadFile(recordPath(dir))
				if err != nil || !bytes.Equal(got, original) {
					t.Fatalf("lost restart record after failed save: %q, %v", got, err)
				}
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
				t.Fatalf("unexpected files after failed rename: %v, %v", entries, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			restart := func() {
				t.Helper()
				start(commands.OpenStore(path, quiet))
				if _, err := os.Stat(recordPath(dir)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("update.json not cleared after save: %v", err)
				}
				reopened := commands.OpenStore(path, quiet)
				if !reopened.IsBad(rec.To) || !slices.Equal(reopened.Pending(), want) {
					t.Fatalf("reopened: refused=%v, pending=%+v", reopened.IsBad(rec.To), reopened.Pending())
				}
			}
			restart()
			// Replay as if the process stopped between saving and removing update.json.
			if err := saveRecord(dir, rec); err != nil {
				t.Fatal(err)
			}
			restart()
		})
	}
}

func TestRestoredFailureNeedsPersistentStore(t *testing.T) {
	dir := t.TempDir()
	rec := record{From: "old", To: "new", Status: statusPending}
	if err := saveRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	g := &Guard{Dir: dir, Current: rec.From, Store: commands.OpenStore("", quiet), Log: quiet}
	if g.Start() || !g.Store.IsBad(rec.To) {
		t.Fatal("missing in-memory refusal")
	}
	if got, ok := loadRecord(dir); !ok || got != rec {
		t.Fatal("memory-only store consumed the restart record")
	}
}

func TestRestoredFailureIgnoresStaleRecord(t *testing.T) {
	dir := t.TempDir()
	rec := record{From: "old", To: "new", Status: statusRolledBack, CommandID: "cmd"}
	if err := saveRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "commands.json")
	g := &Guard{Dir: dir, Current: "other", Store: commands.OpenStore(path, quiet), Log: quiet}
	if g.Start() || g.Store.IsBad(rec.To) || len(g.Store.Pending()) != 0 {
		t.Fatal("stale record produced a failure")
	}
	for _, name := range []string{recordPath(dir), path} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected file %s: %v", name, err)
		}
	}
}
