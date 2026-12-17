package roulette

import (
	"context"
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

func TestRunDueActionsFinishFailureKeepsClaimedEffectAndNeverReplays(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(5000)
	store := newFakeStore()
	label := "Premio ñandú 😀"
	drawID := "draw-fail-ñ😀"
	store.put("ch", bson.M{
		"revision": int64(0), "state": EmptyState(), "dueAt": nil,
		"actionDueAt": int64(4000),
		"actions": bson.A{bson.M{
			"drawId": drawID, "rouletteId": "roulette-ñ😀", "itemId": "item-ñ😀",
			"label": label, "source": "ROULETTE $(user)", "dueAt": 4000, "status": "pending",
		}},
	})
	effects := 0
	executor := &fakeExecutor{fn: func(context.Context, ast.Request) (ast.Result, error) {
		effects++
		return ast.Result{}, nil
	}}
	store.finishErr = errors.New("finish write rejected")
	claimed, err := RunDueActions(ctx, ActionDeps{Store: store, Executor: executor, Clock: clock})
	if err == nil || err.Error() != "finish write rejected" || claimed != 1 {
		t.Fatalf("failed finish = %d %v", claimed, err)
	}
	if effects != 1 {
		t.Fatalf("winner effect executions = %d, want 1", effects)
	}
	row := store.stored("ch")
	if doc.Int(row, "revision") != 1 || row["actionDueAt"] != nil {
		t.Fatalf("row after failed finish = %#v", row)
	}
	action := doc.Map(doc.Array(row, "actions")[0])
	if doc.String(action, "status") != string(ActionRunning) || doc.String(action, "drawId") != drawID ||
		doc.String(action, "label") != label {
		t.Fatalf("action after failed finish = %#v", action)
	}
	if finished, hasFinished := action["finishedAt"]; hasFinished && finished != nil {
		t.Fatalf("failed finish recorded finishedAt = %#v", finished)
	}

	store.finishErr = nil
	retryClaimed, err := RunDueActions(ctx, ActionDeps{Store: store, Executor: executor, Clock: clock})
	if err != nil || retryClaimed != 0 {
		t.Fatalf("retry = %d %v", retryClaimed, err)
	}
	if effects != 1 {
		t.Fatalf("retry replayed winner effect: %d executions", effects)
	}
	if doc.Int(store.stored("ch"), "revision") != 1 {
		t.Fatalf("retry changed revision: %#v", store.stored("ch"))
	}
}

func TestRunDueActionsClaimFailureRecoversOnceAfterFaultClears(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(5000)
	store := newFakeStore()
	label := "Recupera ñ😀"
	drawID := "draw-recover-ñ😀"
	store.put("ch", bson.M{
		"revision": int64(0), "state": EmptyState(), "dueAt": nil,
		"actionDueAt": int64(4000),
		"actions": bson.A{bson.M{
			"drawId": drawID, "rouletteId": "roulette-ñ😀", "itemId": "item-ñ😀",
			"label": label, "source": "ROULETTE $(user)", "dueAt": 4000, "status": "pending",
		}},
	})
	executor := &fakeExecutor{}
	store.updateClaimedErr = errors.New("claim write rejected")
	claimed, err := RunDueActions(ctx, ActionDeps{Store: store, Executor: executor, Clock: clock})
	if err == nil || err.Error() != "claim write rejected" || claimed != 0 {
		t.Fatalf("failed claim = %d %v", claimed, err)
	}
	if requests := executor.snapshotRequests(); len(requests) != 0 {
		t.Fatalf("pre-claim failure executed %d effects", len(requests))
	}
	pendingRow := store.stored("ch")
	pending := doc.Map(doc.Array(pendingRow, "actions")[0])
	if doc.Int(pendingRow, "revision") != 0 || doc.Int(pendingRow, "actionDueAt") != 4000 ||
		doc.String(pending, "status") != string(ActionPending) || doc.String(pending, "label") != label {
		t.Fatalf("pending row after claim failure = %#v", pendingRow)
	}
	if started, hasStarted := pending["startedAt"]; hasStarted && started != nil {
		t.Fatalf("failed claim recorded startedAt = %#v", started)
	}

	store.updateClaimedErr = nil
	recovered, err := RunDueActions(ctx, ActionDeps{Store: store, Executor: executor, Clock: clock})
	if err != nil || recovered != 1 {
		t.Fatalf("recovery = %d %v", recovered, err)
	}
	if requests := executor.snapshotRequests(); len(requests) != 1 {
		t.Fatalf("recovery executions = %d, want 1", len(requests))
	}
	recoveredRow := store.stored("ch")
	done := doc.Map(doc.Array(recoveredRow, "actions")[0])
	if doc.Int(recoveredRow, "revision") != 2 || recoveredRow["actionDueAt"] != nil ||
		doc.String(done, "status") != string(ActionDone) || doc.Int(done, "finishedAt") != 5000 ||
		doc.String(done, "drawId") != drawID || doc.String(done, "label") != label {
		t.Fatalf("recovered row = %#v", recoveredRow)
	}
	replay, err := RunDueActions(ctx, ActionDeps{Store: store, Executor: executor, Clock: clock})
	if err != nil || replay != 0 || len(executor.snapshotRequests()) != 1 {
		t.Fatalf("replay = %d err=%v executions=%d", replay, err, len(executor.snapshotRequests()))
	}
}
