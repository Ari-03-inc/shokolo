package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func openTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, "/library")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestDefaultDir(t *testing.T) {
	xdg := t.TempDir()
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	t.Setenv("HOME", home)
	a, err := DefaultDir("/library")
	if err != nil {
		t.Fatal(err)
	}
	b, err := DefaultDir("/library/movie/..")
	if err != nil {
		t.Fatal(err)
	}
	c, err := DefaultDir("/other")
	if err != nil {
		t.Fatal(err)
	}
	if a != b || a == c || filepath.Dir(a) != filepath.Join(xdg, "shokolo") {
		t.Fatalf("unexpected default dirs: a=%q b=%q c=%q", a, b, c)
	}

	t.Setenv("XDG_STATE_HOME", "")
	fallback, err := DefaultDir("/library")
	if err != nil {
		t.Fatal(err)
	}
	wantParent := filepath.Join(home, ".local", "state", "shokolo")
	if runtime.GOOS == "darwin" {
		wantParent = filepath.Join(home, "Library", "Application Support", "shokolo", "state")
	} else if runtime.GOOS == "windows" {
		if cfg, cfgErr := os.UserConfigDir(); cfgErr == nil {
			wantParent = filepath.Join(cfg, "shokolo", "state")
		}
	}
	if filepath.Dir(fallback) != wantParent {
		t.Fatalf("unexpected HOME fallback: got %q, want parent %q", fallback, wantParent)
	}

	if runtime.GOOS != "windows" {
		t.Setenv("HOME", "")
		if _, err := DefaultDir("/library"); err == nil {
			t.Fatal("expected error when no persistent state directory is configured")
		}
	}
}

func TestConcurrentFreshOpen(t *testing.T) {
	for round := 0; round < 100; round++ {
		dir := filepath.Join(t.TempDir(), "fresh")
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s, err := Open(dir, "/library")
				if err != nil {
					errs <- err
					return
				}
				_ = s.Close()
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("round %d concurrent open failed: %v", round, err)
		}
	}
}

func TestOpenAndMigrate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "local #1 ?")
	s := openTestStore(t, dir)
	for pragma, want := range map[string]string{"journal_mode": "wal", "busy_timeout": "5000", "foreign_keys": "1", "user_version": "1"} {
		var got string
		if err := s.db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Fatalf("%s=%q, %v", pragma, got, err)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "state.db"))
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal(info, err)
	}
	if other, err := Open(dir, "/other"); err == nil {
		other.Close()
		t.Fatal("allowed sharing ownership between roots")
	}
	if _, err := s.db.Exec("PRAGMA user_version=2"); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(dir, "/library"); err == nil {
		other.Close()
		t.Fatal("opened a newer schema")
	}
}

func appendAt(t *testing.T, s *Store, now time.Time, paths ...string) Cursor {
	t.Helper()
	err := s.Update(t.Context(), func(tx *Tx) error { return tx.AppendChanges(paths, now, 3, time.Hour) })
	if err != nil {
		t.Fatal(err)
	}
	_, tail, err := s.Changes(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	return tail
}

func TestJournalRecreationRejectsEvenLowerMarkers(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	now := time.Now()
	old := appendAt(t, s, now, "one")
	if _, err := uuid.Parse(old.Generation); err != nil || old.Sequence != 1 {
		t.Fatal(old, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "state.db")); err != nil {
		t.Fatal(err)
	}
	rebuilt := openTestStore(t, dir)
	tail := appendAt(t, rebuilt, now, "one", "two")
	if tail.Generation == old.Generation || tail.Sequence != 2 {
		t.Fatal(tail)
	}
	if _, _, err := rebuilt.Changes(t.Context(), old.String()); !errors.Is(err, ErrUnusableMarker) {
		t.Fatal(err)
	}
}

func TestCompactionKeepsContiguousSuffixAfterClockStep(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	now := time.Now()
	old := appendAt(t, s, now.Add(-2*time.Hour), "old")
	appendAt(t, s, now, "new")
	appendAt(t, s, now.Add(-2*time.Hour), "clock stepped back")
	tail := appendAt(t, s, now, "latest")
	paths, got, err := s.Changes(t.Context(), old.String())
	if err != nil || got != tail || !reflect.DeepEqual(paths, []string{"new", "clock stepped back", "latest"}) {
		t.Fatal(paths, got, err)
	}
	old.Sequence = 0
	if _, _, err := s.Changes(t.Context(), old.String()); !errors.Is(err, ErrUnusableMarker) {
		t.Fatal(err)
	}
}

func TestReadersSeeOnlyCommittedChanges(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	reader := openTestStore(t, dir)
	before := appendAt(t, s, time.Now(), "original")
	stop := errors.New("abort")
	err := s.Update(t.Context(), func(tx *Tx) error {
		if err := tx.AppendChanges([]string{"pending"}, time.Now(), 3, time.Hour); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		paths, tail, err := reader.Changes(ctx, before.String())
		if err != nil || len(paths) != 0 || tail != before {
			t.Fatalf("dirty read: %v %v %v", paths, tail, err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if after := appendAt(t, s, time.Now(), "after"); after.Sequence != before.Sequence+1 {
		t.Fatal(after)
	}
}

func TestSlotLedgerAndRefreshQueue(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	const scope = "group:1"
	slots := []Slot{
		{SlotKey: SlotKey{Scope: scope, Kind: Folder}, Slug: "Show (2020)"},
		{SlotKey: SlotKey{Scope: scope, Kind: Season, ShokoID: 7, OrderingGroup: "first"}, Number: 1, Tombstone: true},
		{SlotKey: SlotKey{Scope: scope, Kind: Season, ShokoID: 7, OrderingGroup: "second"}, Number: 2},
		{SlotKey: SlotKey{Scope: scope, Kind: Special, ShokoID: 42}, Number: 1},
	}
	now := time.Now().UTC()
	retry := Refresh{Key: scope, Payload: []byte("title"), Attempts: 2, NextAttempt: now.Add(time.Hour), LastError: "offline"}
	err := s.Update(t.Context(), func(tx *Tx) error {
		for _, item := range slots {
			if err := tx.PutSlot(item); err != nil {
				return err
			}
		}
		if err := tx.PutRefresh(Refresh{Key: scope}); err != nil {
			return err
		}
		return tx.PutRefresh(retry)
	})
	if err != nil {
		t.Fatal(err)
	}
	restarted := openTestStore(t, dir)
	if err := restarted.Update(t.Context(), func(tx *Tx) error {
		got, err := tx.Slots(scope)
		if err != nil || !reflect.DeepEqual(got, slots) {
			t.Fatal(got, err)
		}
		conflict := slots[1]
		conflict.ShokoID = 10
		if err := tx.PutSlot(conflict); err == nil {
			t.Fatal("tombstoned number reused")
		}
		slots[1].Tombstone = false
		if err := tx.PutSlot(slots[1]); err != nil {
			return err
		}
		if err := tx.DeleteSlot(slots[3].SlotKey); err != nil {
			return err
		}
		got, err = tx.Slots(scope)
		if !reflect.DeepEqual(got, slots[:3]) {
			t.Fatal(got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if due, err := restarted.DueRefreshes(t.Context(), now, 5); err != nil || len(due) != 0 {
		t.Fatal(due, err)
	}
	if due, err := restarted.DueRefreshes(t.Context(), retry.NextAttempt, 5); err != nil || !reflect.DeepEqual(due, []Refresh{retry}) {
		t.Fatal(due, err)
	}
	if err := restarted.Update(t.Context(), func(tx *Tx) error { return tx.DeleteRefresh(scope) }); err != nil {
		t.Fatal(err)
	}
	if due, err := s.DueRefreshes(t.Context(), retry.NextAttempt, 5); err != nil || len(due) != 0 {
		t.Fatal(due, err)
	}
}
