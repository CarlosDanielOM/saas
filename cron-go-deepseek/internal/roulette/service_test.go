package roulette

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func TestSettleDueSettlesDueChannelsAndDrainsReadyBacklog(t *testing.T) {
	ctx := context.Background()
	now := int64(1500)
	clock := newFakeClock(now)
	store := newFakeStore()
	dueState := func(hideAt any) bson.M {
		state := EmptyState()
		state["visible"] = true
		state["hideAt"] = hideAt
		return state
	}
	store.put("ch1", bson.M{"revision": int64(3), "state": dueState(int64(1000)), "dueAt": int64(1000), "actions": bson.A{}, "actionDueAt": nil})
	store.put("ch2", bson.M{"revision": int64(3), "state": dueState(int64(1000)), "dueAt": int64(1000), "actions": bson.A{}, "actionDueAt": nil})
	store.put("future", bson.M{"revision": int64(1), "state": dueState(int64(2000)), "dueAt": int64(2000), "actions": bson.A{}, "actionDueAt": nil})

	result, err := SettleDue(ctx, store, clock)
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed != 2 || result.Fetched != 2 || result.Ready {
		t.Fatalf("result = %#v", result)
	}
	for _, id := range []string{"ch1", "ch2"} {
		row := store.stored(id)
		if doc.Int(row, "revision") != 4 || doc.Bool(doc.Map(row, "state"), "visible") ||
			doc.Map(row, "state")["hideAt"] != nil || row["dueAt"] != nil {
			t.Fatalf("%s row = %#v", id, row)
		}
	}
	future := store.stored("future")
	if doc.Int(future, "revision") != 1 || doc.Int(future, "dueAt") != 2000 {
		t.Fatalf("future row changed: %#v", future)
	}

	bulk := newFakeStore()
	for index := 0; index < 101; index++ {
		id := fmt.Sprintf("ch-%03d", index)
		bulk.put(id, bson.M{
			"revision": int64(0), "state": dueState(now - 500), "dueAt": now - 500,
			"actions": bson.A{}, "actionDueAt": nil,
		})
	}
	first, err := SettleDue(ctx, bulk, clock)
	if err != nil {
		t.Fatal(err)
	}
	if first.Changed != 100 || first.Fetched != 100 || !first.Ready {
		t.Fatalf("first pass = %#v", first)
	}
	second, err := SettleDue(ctx, bulk, clock)
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed != 1 || second.Fetched != 1 || second.Ready {
		t.Fatalf("second pass = %#v", second)
	}
	if doc.Int(bulk.stored("ch-100"), "revision") != 1 || bulk.stored("ch-100")["dueAt"] != nil {
		t.Fatalf("last row = %#v", bulk.stored("ch-100"))
	}
}

func TestSettleDueStaleDeadlineBlocksReadyWithoutError(t *testing.T) {
	ctx := context.Background()
	now := int64(2000)
	clock := newFakeClock(now)
	store := newFakeStore()
	staleState := EmptyState()
	staleState["visible"] = true
	store.put("a-stale", bson.M{
		"revision": int64(1), "state": staleState, "dueAt": int64(1500),
		"actions": bson.A{}, "actionDueAt": nil,
	})
	for index := 0; index < 101; index++ {
		state := EmptyState()
		state["visible"] = true
		state["hideAt"] = int64(1500)
		store.put(fmt.Sprintf("b-%03d", index), bson.M{
			"revision": int64(0), "state": state, "dueAt": int64(1500),
			"actions": bson.A{}, "actionDueAt": nil,
		})
	}
	result, err := SettleDue(ctx, store, clock)
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed != 99 || result.Fetched != 100 || result.Ready {
		t.Fatalf("result = %#v", result)
	}
	if store.count("DueChannelExists") != 0 {
		t.Fatal("blocked pass must not ask whether more deadlines are ready")
	}
	stale := store.stored("a-stale")
	if doc.Int(stale, "revision") != 1 || doc.Int(stale, "dueAt") != 1500 {
		t.Fatalf("stale row changed: %#v", stale)
	}
}

func TestSettleDueCASConflictRetriesAndBusyReturnsTypedError(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(1000)
	store := newFakeStore()
	state := EmptyState()
	state["visible"] = true
	state["hideAt"] = int64(1000)
	store.put("ch", bson.M{
		"revision": int64(0), "state": state, "dueAt": int64(1000),
		"actions": bson.A{}, "actionDueAt": nil,
	})
	store.settleConflictAdvances = 1
	result, err := SettleDue(ctx, store, clock)
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed != 1 || result.Fetched != 1 || result.Ready {
		t.Fatalf("result = %#v", result)
	}
	row := store.stored("ch")
	if doc.Int(row, "revision") != 2 || doc.Bool(doc.Map(row, "state"), "visible") || row["dueAt"] != nil {
		t.Fatalf("row after retry = %#v", row)
	}
	if store.count("UpdateSettled") != 2 || store.count("FindChannel") != 2 {
		t.Fatalf("update calls=%d find calls=%d", store.count("UpdateSettled"), store.count("FindChannel"))
	}

	busyStore := newFakeStore()
	busyStore.put("ch", bson.M{
		"revision": int64(0), "state": cloneTestDocument(state), "dueAt": int64(1000),
		"actions": bson.A{}, "actionDueAt": nil,
	})
	busyStore.settleFailures = 20
	_, err = SettleDue(ctx, busyStore, clock)
	var typed *RouletteError
	if !errors.As(err, &typed) || typed.Code != "busy" || typed.Message != "Roulette is busy" || typed.Status != 409 {
		t.Fatalf("busy err = %#v", err)
	}
	if busyStore.count("UpdateSettled") != 20 {
		t.Fatalf("update attempts = %d, want 20", busyStore.count("UpdateSettled"))
	}
	if doc.Int(busyStore.stored("ch"), "revision") != 0 {
		t.Fatal("busy row must remain untouched")
	}

	failingStore := newFakeStore()
	failingStore.put("ch", bson.M{
		"revision": int64(0), "state": cloneTestDocument(state), "dueAt": int64(1000),
		"actions": bson.A{}, "actionDueAt": nil,
	})
	failingStore.updateSettledErr = errors.New("mongo unavailable")
	if _, err := SettleDue(ctx, failingStore, clock); err == nil || err.Error() != "mongo unavailable" {
		t.Fatalf("storage error = %v", err)
	}
}

func TestSettleDueStorageFailureLeavesDueStateAndRecoversOnce(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(2000)
	store := newFakeStore()
	dueState := EmptyState()
	dueState["visible"] = true
	dueState["hideAt"] = int64(1500)
	dueState["history"] = bson.A{bson.M{"id": "old-draw-ñ😀"}}
	store.put("ch", bson.M{
		"revision": int64(0), "state": dueState, "dueAt": int64(1500),
		"actions": bson.A{}, "actionDueAt": nil,
	})
	store.updateSettledErr = errors.New("validator rejected update")
	result, err := SettleDue(ctx, store, clock)
	if err == nil || err.Error() != "validator rejected update" || result.Changed != 0 {
		t.Fatalf("failed settle = %#v err=%v", result, err)
	}
	failed := store.stored("ch")
	failedState := doc.Map(failed, "state")
	if doc.Int(failed, "revision") != 0 || doc.Int(failed, "dueAt") != 1500 ||
		!doc.Bool(failedState, "visible") || doc.Int(failedState, "hideAt") != 1500 {
		t.Fatalf("failed settle changed row: %#v", failed)
	}
	history := doc.Array(failedState, "history")
	if len(history) != 1 || doc.String(doc.Map(history[0]), "id") != "old-draw-ñ😀" {
		t.Fatalf("failed settle corrupted history: %#v", failedState["history"])
	}

	store.updateSettledErr = nil
	recovered, err := SettleDue(ctx, store, clock)
	if err != nil || recovered.Changed != 1 || recovered.Fetched != 1 || recovered.Ready {
		t.Fatalf("recovered settle = %#v err=%v", recovered, err)
	}
	row := store.stored("ch")
	stateAfter := doc.Map(row, "state")
	if doc.Int(row, "revision") != 1 || row["dueAt"] != nil ||
		doc.Bool(stateAfter, "visible") || stateAfter["hideAt"] != nil {
		t.Fatalf("recovered row = %#v", row)
	}
	history = doc.Array(stateAfter, "history")
	if len(history) != 1 || doc.String(doc.Map(history[0]), "id") != "old-draw-ñ😀" {
		t.Fatalf("recovered history = %#v", stateAfter["history"])
	}

	replay, err := SettleDue(ctx, store, clock)
	if err != nil || replay.Changed != 0 || replay.Fetched != 0 || replay.Ready {
		t.Fatalf("replay settle = %#v err=%v", replay, err)
	}
	if doc.Int(store.stored("ch"), "revision") != 1 {
		t.Fatalf("replay changed revision: %#v", store.stored("ch"))
	}
}

func TestSnapshotLoadsMissingChannelAndDuplicateFirstWriteRace(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(5000)
	store := newFakeStore()
	out, err := Snapshot(ctx, store, clock, "new-ñ😀")
	if err != nil {
		t.Fatal(err)
	}
	if out["revision"] != int64(0) || out["serverTime"] != int64(5000) || doc.Bool(out, "visible") ||
		len(doc.Array(out, "roulettes")) != 0 || len(doc.Array(out, "history")) != 0 || out["hideAt"] != nil {
		t.Fatalf("snapshot = %#v", out)
	}
	runs, ok := out["actionRuns"].([]ActionRun)
	if !ok || len(runs) != 0 {
		t.Fatalf("actionRuns = %#v", out["actionRuns"])
	}
	stored := store.stored("new-ñ😀")
	if stored == nil || doc.Int(stored, "revision") != 0 || doc.Bool(stored, "state", "visible") {
		t.Fatalf("inserted row = %#v", stored)
	}
	for _, field := range []string{"tokenHash", "dueAt", "actionDueAt"} {
		if value, exists := stored[field]; !exists || value != nil {
			t.Fatalf("default %s = %#v exists=%v", field, value, exists)
		}
	}
	if len(doc.Array(stored, "receipts")) != 0 || len(doc.Array(stored, "actions")) != 0 {
		t.Fatalf("default arrays = %#v %#v", stored["receipts"], stored["actions"])
	}

	raceStore := newFakeStore()
	raceStore.duplicateInsertDocument = func(id string) bson.M {
		return DefaultChannelDocument(id)
	}
	raceOut, err := Snapshot(ctx, raceStore, clock, "race")
	if err != nil {
		t.Fatal(err)
	}
	if raceOut["revision"] != int64(0) || raceStore.count("InsertChannel") != 1 || raceStore.count("FindChannel") != 2 {
		t.Fatalf("race snapshot=%#v inserts=%d finds=%d", raceOut, raceStore.count("InsertChannel"), raceStore.count("FindChannel"))
	}

	brokenStore := newFakeStore()
	brokenStore.put("broken", bson.M{"revision": int64(0), "dueAt": nil})
	if _, err := Snapshot(ctx, brokenStore, clock, "broken"); err == nil {
		t.Fatal("missing state must fail")
	}
}

func TestSnapshotSettlesAndReturnsLastHundredActionRuns(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(3000)
	store := newFakeStore()
	actions := make(bson.A, 0, 105)
	for index := 0; index < 105; index++ {
		actions = append(actions, bson.M{
			"drawId": fmt.Sprintf("draw-%03d", index),
			"status": "done",
			"source": "ROULETTE ñ😀",
		})
	}
	state := EmptyState()
	state["visible"] = true
	state["hideAt"] = int64(2500)
	store.put("ch", bson.M{
		"revision": int64(2), "state": state, "dueAt": int64(2500),
		"actions": actions, "actionDueAt": nil,
	})
	out, err := Snapshot(ctx, store, clock, "ch")
	if err != nil {
		t.Fatal(err)
	}
	if out["revision"] != int64(3) || out["serverTime"] != int64(3000) || doc.Bool(out, "visible") || out["hideAt"] != nil {
		t.Fatalf("snapshot = %#v", out)
	}
	runs := out["actionRuns"].([]ActionRun)
	if len(runs) != 100 || runs[0].DrawID != "draw-005" || runs[99].DrawID != "draw-104" || runs[0].Status != "done" {
		t.Fatalf("runs len=%d first=%#v last=%#v", len(runs), runs[0], runs[99])
	}
	row := store.stored("ch")
	if len(doc.Array(row, "actions")) != 105 || doc.Int(row, "revision") != 3 {
		t.Fatalf("stored row = %#v", row)
	}
}

func TestChannelValidationUsesNativeUTF8Runes(t *testing.T) {
	if err := validateChannel("ñ😀"); err != nil {
		t.Fatalf("multibyte channel rejected: %v", err)
	}
	hundred := ""
	for len([]rune(hundred)) < 100 {
		hundred += "😀"
	}
	if err := validateChannel(hundred); err != nil {
		t.Fatalf("100-rune channel rejected: %v", err)
	}
	if err := validateChannel(hundred + "a"); err == nil {
		t.Fatal("101-rune channel accepted")
	}
	if err := validateChannel("  "); err == nil {
		t.Fatal("blank channel accepted")
	}
	if clockNowMillis(nil) <= 0 {
		t.Fatal("real-clock millisecond fallback must be positive")
	}
}
