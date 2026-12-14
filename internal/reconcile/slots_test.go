package reconcile

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/Ari-03-inc/shokolo/internal/state"
)

func TestSlotLedgerSurvivesPreviewRemovalAndRestart(t *testing.T) {
	f := &fakeShoko{
		files:       map[int]fakeFile{1: {"one.mkv", 7, 42}, 2: {"S01E13.mkv", 8, 43}},
		seriesGroup: map[int]int{7: 3, 8: 3},
		episodes:    map[int][2]int{42: {7, 1}, 43: {8, 1}},
	}
	engine, _ := newSweepEngine(t, f)
	ctx := t.Context()
	read := func() state.SlotLedger {
		t.Helper()
		slots, err := engine.reconciler.Store().Slots()
		if err != nil {
			t.Fatal(err)
		}
		return slots
	}
	assertSlot := func(slots state.SlotLedger, id, number int, removed bool) {
		t.Helper()
		k := state.SlotKey{Scope: "group:3", Kind: state.Season, ShokoID: id, OrderingGroup: "default"}
		slot, ok := slots[k]
		if !ok || slot.Tombstone != removed || slot.Number != number {
			t.Fatalf("series %d, expected %d (removed %v), got %+v", id, number, removed, slot)
		}
	}
	if _, err := engine.Step(ctx, 0); err != nil {
		t.Fatal(err)
	}
	initial := read()
	assertSlot(initial, 7, 1, false)
	assertSlot(initial, 8, 2, false)
	f.update(func() {
		f.memberOrder = []int{5, 6, 9, 7, 8}
		f.seriesGroup[5], f.seriesGroup[6], f.seriesGroup[9] = 3, 3, 3
		f.movies = map[int]bool{9: true}
		f.files[3] = fakeFile{"prequel.mkv", 5, 44}
		f.episodes[44] = [2]int{5, 1}
		f.groupNames = map[int]string{3: "New title"}
	})
	preview, err := engine.Preview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSlot(preview.Slots, 5, 3, false)
	if !maps.Equal(initial, read()) {
		t.Fatal("preview changed the ledger")
	}
	if pending, err := engine.Pending(ctx); err != nil || pending {
		t.Fatal("preview left a checkpoint", err)
	}
	out, err := engine.Apply(ctx, Changes{Files: []int{3}})
	if err != nil {
		t.Fatal(err)
	}
	assertSlot(read(), 6, 4, false)
	if len(read()) != 5 {
		t.Fatal(read())
	}
	found := false
	for _, entry := range out.Plan.Entries {
		if entry.ShokoSeriesID == 8 {
			found = strings.Contains(entry.LogicalPath, "Series/Group 3 (2020)/Season 02/Series 8 - S02E01")
		}
	}
	if !found {
		t.Fatal(out.Plan.Entries)
	}
	f.update(func() { f.hiddenSeries = map[int]bool{7: true} })
	if _, err := engine.Apply(ctx, Changes{Groups: []int{3}}); err != nil {
		t.Fatal(err)
	}
	assertSlot(read(), 7, 1, true)
	assertSlot(read(), 8, 2, false)
	restarted, err := New(Config{Client: engine.client, Reconciler: engine.reconciler, ManagedFolderMap: engine.managedFolderMap})
	if err != nil {
		t.Fatal(err)
	}
	view, err := restarted.View()
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(view.Plan.Slots, read()) || view.Plan.Layouts["group:3"].SeasonNumber(8) != 2 {
		t.Fatal(view.Plan.Slots)
	}
	f.update(func() {
		f.hiddenSeries = nil
		f.seriesGroup[4] = 3
		f.memberOrder = []int{4, 6, 8, 5, 7}
	})
	if _, err := restarted.Step(ctx, 0); err != nil {
		t.Fatal(err)
	}
	slots := read()
	assertSlot(slots, 7, 1, false)
	assertSlot(slots, 8, 2, false)
	assertSlot(slots, 4, 5, false)
}

func TestSnapshotAndSlotsRollBackTogether(t *testing.T) {
	engine, _ := newSweepEngine(t, &fakeShoko{})
	store := engine.reconciler.Store()
	key := state.SlotKey{Scope: "series:7", Kind: state.Season, ShokoID: 7, OrderingGroup: "default"}
	publish, err := engine.newState().snapshotCommit(true, nil, state.SlotLedger{key: {SlotKey: key, Number: 1}})
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("abort publish")
	err = store.Update(t.Context(), func(tx *state.Tx) error {
		if err := publish(tx); err != nil {
			return err
		}
		rows, err := tx.Slots(key.Scope)
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if slots, err := store.Slots(); err != nil || len(slots) != 0 {
		t.Fatal(slots, err)
	}
	if rev, err := store.Revision(); err != nil || rev != "" {
		t.Fatal(rev, err)
	}
}
