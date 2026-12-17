package roulette

import (
	"context"
	"errors"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

type fakeExecutor struct {
	mu       sync.Mutex
	requests []ast.Request
	result   ast.Result
	err      error
	fn       func(context.Context, ast.Request) (ast.Result, error)
}

func (f *fakeExecutor) Execute(ctx context.Context, request ast.Request) (ast.Result, error) {
	if err := ctx.Err(); err != nil {
		return ast.Result{}, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, request)
	fn := f.fn
	result := f.result
	err := f.err
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, request)
	}
	return result, err
}

func (f *fakeExecutor) snapshotRequests() []ast.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ast.Request, len(f.requests))
	copy(out, f.requests)
	return out
}

type fakeOwnerLookup struct {
	mu       sync.Mutex
	accounts map[string]*OwnerAccount
	err      error
	calls    int
}

func (f *fakeOwnerLookup) GetOwner(ctx context.Context, channelID string) (*OwnerAccount, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	account := f.accounts[channelID]
	if account == nil {
		return nil, nil
	}
	copied := *account
	return &copied, nil
}

type fakeLogEntry struct {
	level   string
	message string
	fields  map[string]any
}

type fakeLog struct {
	mu      sync.Mutex
	entries []fakeLogEntry
}

func (l *fakeLog) Log(_ context.Context, level, message string, fields map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.entries = append(l.entries, fakeLogEntry{level: level, message: message, fields: copied})
}

func (l *fakeLog) snapshot() []fakeLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]fakeLogEntry, len(l.entries))
	copy(out, l.entries)
	return out
}

func TestClaimActionPersistsRunningCASAndPreservesUTF8(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	actions := bson.A{
		bson.M{"drawId": "later", "rouletteId": "r", "itemId": "i0", "label": "later", "source": "x", "dueAt": 2000, "status": "pending"},
		bson.M{
			"drawId": "chosen", "rouletteId": "r-ñ😀", "itemId": "i-1", "label": "Premio ñandú 😀",
			"source": `ROULETTE $(upper "ñandú 😀")`, "dueAt": 900, "status": "pending",
			"actor": bson.M{
				"userId": "u-ñ", "userLogin": "login-ñ", "userDisplayName": "Nombre 😀", "argument": "arg ñ😀",
			},
			"frozen": true,
		},
		bson.M{"drawId": "other", "rouletteId": "r", "itemId": "i2", "label": "otro", "source": "y", "dueAt": 400, "status": "pending"},
	}
	store.put("ch", bson.M{
		"revision": int64(7), "state": EmptyState(), "dueAt": nil,
		"actions": actions, "actionDueAt": int64(400),
	})
	job, err := ClaimAction(ctx, store, "ch", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if job == nil || job.DrawID != "chosen" || job.Status != ActionRunning || job.StartedAt == nil || *job.StartedAt != 1000 {
		t.Fatalf("job = %#v", job)
	}
	if job.Label != "Premio ñandú 😀" || job.Source != `ROULETTE $(upper "ñandú 😀")` ||
		job.RouletteID != "r-ñ😀" || job.Actor == nil || job.Actor.UserID != "u-ñ" ||
		job.Actor.UserLogin != "login-ñ" || job.Actor.UserDisplayName != "Nombre 😀" || job.Actor.Argument != "arg ñ😀" {
		t.Fatalf("job fields = %#v actor=%#v", job, job.Actor)
	}
	stored := store.stored("ch")
	if doc.Int(stored, "revision") != 8 || doc.Int(stored, "actionDueAt") != 400 {
		t.Fatalf("stored revision=%v actionDueAt=%#v", stored["revision"], stored["actionDueAt"])
	}
	savedActions := doc.Array(stored, "actions")
	if len(savedActions) != 3 {
		t.Fatalf("actions len = %d", len(savedActions))
	}
	if doc.String(doc.Map(savedActions[0]), "status") != "pending" {
		t.Fatal("earlier future action changed")
	}
	claimed := doc.Map(savedActions[1])
	if doc.String(claimed, "status") != "running" || doc.Int(claimed, "startedAt") != 1000 ||
		doc.String(claimed, "label") != "Premio ñandú 😀" || !doc.Bool(claimed, "frozen") {
		t.Fatalf("claimed action = %#v", claimed)
	}
	if _, hasFinished := claimed["finishedAt"]; hasFinished {
		t.Fatal("claim must not set finishedAt")
	}
	if doc.String(doc.Map(savedActions[2]), "status") != "pending" {
		t.Fatal("later pending action changed")
	}

	next, err := ClaimAction(ctx, store, "ch", 1000)
	if err != nil || next == nil || next.DrawID != "other" {
		t.Fatalf("next claim = %#v err=%v", next, err)
	}
	if doc.Int(store.stored("ch"), "actionDueAt") != 2000 {
		t.Fatalf("actionDueAt after second claim = %#v", store.stored("ch")["actionDueAt"])
	}
	last, err := ClaimAction(ctx, store, "ch", 2000)
	if err != nil || last == nil || last.DrawID != "later" {
		t.Fatalf("last claim = %#v err=%v", last, err)
	}
	if store.stored("ch")["actionDueAt"] != nil {
		t.Fatalf("actionDueAt after last claim = %#v", store.stored("ch")["actionDueAt"])
	}
	none, err := ClaimAction(ctx, store, "ch", 3000)
	if err != nil || none != nil {
		t.Fatalf("empty claim = %#v err=%v", none, err)
	}
}

func TestClaimActionSingleWinnerAcrossConcurrencyAndFailures(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	store.put("race", bson.M{
		"revision": int64(0), "state": EmptyState(), "dueAt": nil,
		"actionDueAt": int64(1000),
		"actions": bson.A{bson.M{
			"drawId": "d1", "rouletteId": "r", "itemId": "i", "label": "Winner",
			"source": "ROULETTE", "dueAt": 1000, "status": "pending",
		}},
	})
	var wg sync.WaitGroup
	results := make(chan *WinnerAction, 8)
	errs := make(chan error, 8)
	for index := 0; index < 8; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			job, err := ClaimAction(ctx, store, "race", 1000)
			if err != nil {
				errs <- err
				return
			}
			if job != nil {
				results <- job
			}
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	won := 0
	for range results {
		won++
	}
	if won != 1 {
		t.Fatalf("claims won = %d, want 1", won)
	}
	stored := store.stored("race")
	if doc.Int(stored, "revision") != 1 || doc.String(doc.Map(doc.Array(stored, "actions")[0]), "status") != "running" {
		t.Fatalf("race doc = %#v", stored)
	}

	lostStore := newFakeStore()
	lostStore.put("ch", bson.M{
		"revision": int64(0), "state": EmptyState(), "dueAt": nil,
		"actionDueAt": int64(1000),
		"actions": bson.A{bson.M{
			"drawId": "d1", "rouletteId": "r", "itemId": "i", "label": "Winner",
			"source": "ROULETTE", "dueAt": 1000, "status": "pending",
		}},
	})
	lostStore.claimFailures = 20
	job, err := ClaimAction(ctx, lostStore, "ch", 1000)
	if err != nil || job != nil {
		t.Fatalf("20 lost CAS = %#v err=%v", job, err)
	}
	if lostStore.count("UpdateClaimed") != 20 || doc.Int(lostStore.stored("ch"), "revision") != 0 {
		t.Fatalf("lost attempts=%d doc=%#v", lostStore.count("UpdateClaimed"), lostStore.stored("ch"))
	}
	if missing, err := ClaimAction(ctx, lostStore, "missing", 1000); err != nil || missing != nil {
		t.Fatalf("missing doc claim = %#v err=%v", missing, err)
	}
	blocked, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ClaimAction(blocked, lostStore, "ch", 1000); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled claim err = %v", err)
	}
}

func TestExecuteWinnerActionRequestActorAuthorizationAndMultibyte(t *testing.T) {
	ctx := context.Background()
	owners := &fakeOwnerLookup{accounts: map[string]*OwnerAccount{
		"chan-😀": &OwnerAccount{ID: "chan-😀", Name: "Dueño ñandú", PlanTier: "pro"},
	}}
	executor := &fakeExecutor{}
	job := WinnerAction{
		DrawID: "draw-ñ", RouletteID: "r-1", ItemID: "i-1", Label: "Premio ñandú 😀",
		Source: `ROULETTE $(upper "ñandú 😀") $(roulette_item)`,
		Actor: &DrawActor{
			UserID: "u-1", UserLogin: "login-ñ", UserDisplayName: "Nombre 😀", Argument: "arg ñ😀",
		},
	}
	if err := ExecuteWinnerAction(ctx, ExecuteDeps{Executor: executor, Owners: owners}, "chan-😀", job); err != nil {
		t.Fatal(err)
	}
	requests := executor.snapshotRequests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	req := requests[0]
	if req.Mode != ast.ModeExecute || req.Source != job.Source || !req.LiteralArguments || !req.Delivery.ChatEnabled {
		t.Fatalf("request = %#v", req)
	}
	spec := req.Context
	if spec.ChannelID != "chan-😀" || spec.ScopeType != "roulette" || spec.ScopeName != "r-1" ||
		spec.UserPlan != ast.PlanPro || spec.UserLevel == nil || *spec.UserLevel != ast.BroadcasterUserLevel ||
		spec.Argument != "arg ñ😀" {
		t.Fatalf("context = %#v", spec)
	}
	if spec.Variables["roulette_id"] != "r-1" || spec.Variables["roulette_draw_id"] != "draw-ñ" ||
		spec.Variables["roulette_item_id"] != "i-1" || spec.Variables["roulette_item"] != "Premio ñandú 😀" {
		t.Fatalf("variables = %#v", spec.Variables)
	}
	if spec.EventData["chatter_user_id"] != "u-1" || spec.EventData["chatter_user_login"] != "login-ñ" ||
		spec.EventData["chatter_user_name"] != "Nombre 😀" {
		t.Fatalf("event data = %#v", spec.EventData)
	}
}

func TestExecuteWinnerActionFallbackActorProviderErrorAndDeliveryFailure(t *testing.T) {
	ctx := context.Background()
	job := WinnerAction{DrawID: "d", RouletteID: "r", ItemID: "i", Label: "Premio", Source: "ROULETTE"}
	ownerError := &fakeOwnerLookup{err: errors.New("cache dependency down")}
	executor := &fakeExecutor{}
	if err := ExecuteWinnerAction(ctx, ExecuteDeps{Executor: executor, Owners: ownerError}, "chan-1", job); err != nil {
		t.Fatalf("owner lookup error must fall back, got %v", err)
	}
	req := executor.snapshotRequests()[0]
	if req.Context.UserPlan != ast.PlanFree || req.Context.Argument != "" ||
		req.Context.EventData["chatter_user_id"] != "chan-1" ||
		req.Context.EventData["chatter_user_login"] != "" || req.Context.EventData["chatter_user_name"] != "" {
		t.Fatalf("provider error fallback = %#v", req.Context)
	}

	owners := &fakeOwnerLookup{accounts: map[string]*OwnerAccount{
		"chan-1": &OwnerAccount{ID: "chan-1", Name: "Canal ñandú", PlanTier: "premium"},
	}}
	executor = &fakeExecutor{}
	emptyActorJob := job
	emptyActorJob.Actor = &DrawActor{UserID: "", UserLogin: "ignored", UserDisplayName: "ignored", Argument: "ignored"}
	if err := ExecuteWinnerAction(ctx, ExecuteDeps{Executor: executor, Owners: owners}, "chan-1", emptyActorJob); err != nil {
		t.Fatal(err)
	}
	req = executor.snapshotRequests()[0]
	if req.Context.UserPlan != ast.PlanPremium || req.Context.Argument != "" ||
		req.Context.EventData["chatter_user_id"] != "chan-1" ||
		req.Context.EventData["chatter_user_login"] != "Canal ñandú" ||
		req.Context.EventData["chatter_user_name"] != "Canal ñandú" {
		t.Fatalf("fallback actor = %#v", req.Context)
	}

	deliveryExecutor := &fakeExecutor{result: ast.Result{Delivery: ast.DeliveryResult{Error: true, Message: "fixture failure", Status: 403}}}
	err := ExecuteWinnerAction(ctx, ExecuteDeps{Executor: deliveryExecutor, Owners: owners}, "chan-1", job)
	if err == nil || err.Error() != "Winner action delivery failed" {
		t.Fatalf("delivery error = %v", err)
	}
	engineError := errors.New("engine exploded")
	errExecutor := &fakeExecutor{err: engineError}
	if err := ExecuteWinnerAction(ctx, ExecuteDeps{Executor: errExecutor, Owners: owners}, "chan-1", job); !errors.Is(err, engineError) {
		t.Fatalf("executor error = %v", err)
	}
	if err := ExecuteWinnerAction(ctx, ExecuteDeps{Owners: owners}, "chan-1", job); err == nil {
		t.Fatal("nil executor must fail")
	}
}

func TestRunDueActionsSettlesClaimsExecutesAndNeverReplaysFailed(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(5000)
	store := newFakeStore()
	doneState := rouletteTestState("remove-item", nil)
	store.put("chDone", bson.M{
		"revision": int64(0), "state": doneState, "dueAt": int64(4000),
		"actionDueAt": int64(4000),
		"actions": bson.A{bson.M{
			"drawId": "d-done", "rouletteId": "roulette-1", "itemId": "item-1",
			"label": "Premio ñandú 😀", "source": "ROULETTE_DONE $(user)",
			"dueAt": 4000, "status": "pending",
			"actor": bson.M{"userId": "u1", "userLogin": "viewer", "userDisplayName": "Visor 😀"},
		}},
	})
	store.put("chFail", bson.M{
		"revision": int64(0), "state": EmptyState(), "dueAt": nil,
		"actionDueAt": int64(4000),
		"actions": bson.A{bson.M{
			"drawId": "d-fail", "rouletteId": "r-fail", "itemId": "i-fail",
			"label": "Fail", "source": "ROULETTE_FAIL", "dueAt": 4000, "status": "pending",
		}},
	})
	owners := &fakeOwnerLookup{accounts: map[string]*OwnerAccount{
		"chDone": &OwnerAccount{ID: "chDone", Name: "Dueño ñ😀", PlanTier: "pro"},
	}}
	executor := &fakeExecutor{fn: func(_ context.Context, request ast.Request) (ast.Result, error) {
		if request.Context.ChannelID == "chFail" {
			return ast.Result{Delivery: ast.DeliveryResult{Error: true, Message: "fixture failure", Status: 403}}, nil
		}
		return ast.Result{}, nil
	}}
	log := &fakeLog{}
	deps := ActionDeps{Store: store, Executor: executor, Owners: owners, Clock: clock, Log: log.Log}
	claimed, err := RunDueActions(ctx, deps)
	if err != nil {
		t.Fatal(err)
	}
	if claimed != 2 {
		t.Fatalf("claimed = %d, want 2", claimed)
	}
	requests := executor.snapshotRequests()
	if len(requests) != 2 {
		t.Fatalf("executor calls = %d", len(requests))
	}
	sawDone := false
	for _, request := range requests {
		if request.Context.ChannelID == "chDone" {
			sawDone = true
			if request.Context.Variables["roulette_item"] != "Premio ñandú 😀" ||
				request.Source != "ROULETTE_DONE $(user)" || request.Context.UserPlan != ast.PlanPro ||
				request.Context.EventData["chatter_user_name"] != "Visor 😀" {
				t.Fatalf("done request = %#v", request)
			}
		}
	}
	if !sawDone {
		t.Fatal("done channel request missing")
	}

	doneRow := store.stored("chDone")
	if doc.Int(doneRow, "revision") != 3 || doneRow["dueAt"] != nil || doneRow["actionDueAt"] != nil {
		t.Fatalf("done row = %#v", doneRow)
	}
	doneStateDoc := doc.Map(doneRow, "state")
	if len(doc.Array(doneStateDoc, "history")) != 1 || len(doc.Array(doc.Map(doc.Array(doneStateDoc, "roulettes")[0]), "items")) != 0 {
		t.Fatalf("done state = %#v", doneStateDoc)
	}
	doneAction := doc.Map(doc.Array(doneRow, "actions")[0])
	if doc.String(doneAction, "status") != "done" || doc.Int(doneAction, "finishedAt") != 5000 {
		t.Fatalf("done action = %#v", doneAction)
	}
	if doc.String(doneAction, "label") != "Premio ñandú 😀" || doc.String(doneAction, "source") != "ROULETTE_DONE $(user)" {
		t.Fatalf("done action record was rewritten: %#v", doneAction)
	}

	failRow := store.stored("chFail")
	if doc.Int(failRow, "revision") != 2 || failRow["actionDueAt"] != nil {
		t.Fatalf("fail row = %#v", failRow)
	}
	failAction := doc.Map(doc.Array(failRow, "actions")[0])
	if doc.String(failAction, "status") != "failed" || doc.Int(failAction, "finishedAt") != 5000 {
		t.Fatalf("fail action = %#v", failAction)
	}
	entries := log.snapshot()
	if len(entries) != 1 || entries[0].level != "error" || entries[0].message != "Roulette winner action failed" ||
		entries[0].fields["channelId"] != "chFail" || entries[0].fields["drawId"] != "d-fail" {
		t.Fatalf("log entries = %#v", entries)
	}

	replayClaimed, err := RunDueActions(ctx, deps)
	if err != nil || replayClaimed != 0 {
		t.Fatalf("replay = %d err=%v", replayClaimed, err)
	}
	if len(executor.snapshotRequests()) != 2 || len(log.snapshot()) != 1 {
		t.Fatal("failed/done actions must never replay")
	}
}

func TestRunDueActionsLimitsFourAndPreClaimFailureLeavesPending(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(10000)
	store := newFakeStore()
	for index := 0; index < 5; index++ {
		id := "batch-" + string(rune('a'+index))
		due := int64(1000 + index)
		store.put(id, bson.M{
			"revision": int64(0), "state": EmptyState(), "dueAt": nil,
			"actionDueAt": due,
			"actions": bson.A{bson.M{
				"drawId": "d-" + id, "rouletteId": "r", "itemId": "i",
				"label": "L", "source": "ROULETTE", "dueAt": due, "status": "pending",
			}},
		})
	}
	executor := &fakeExecutor{}
	deps := ActionDeps{Store: store, Executor: executor, Clock: clock}
	first, err := RunDueActions(ctx, deps)
	if err != nil || first != 4 {
		t.Fatalf("first pass = %d err=%v", first, err)
	}
	if len(executor.snapshotRequests()) != 4 {
		t.Fatalf("first executor calls = %d", len(executor.snapshotRequests()))
	}
	last := store.stored("batch-e")
	if doc.String(doc.Map(doc.Array(last, "actions")[0]), "status") != "pending" || doc.Int(last, "revision") != 0 {
		t.Fatalf("fifth row changed early: %#v", last)
	}
	second, err := RunDueActions(ctx, deps)
	if err != nil || second != 1 || len(executor.snapshotRequests()) != 5 {
		t.Fatalf("second pass = %d err=%v calls=%d", second, err, len(executor.snapshotRequests()))
	}

	failing := newFakeStore()
	failing.put("pending", bson.M{
		"revision": int64(0), "state": EmptyState(), "dueAt": nil,
		"actionDueAt": int64(1000),
		"actions": bson.A{bson.M{
			"drawId": "d", "rouletteId": "r", "itemId": "i",
			"label": "L", "source": "ROULETTE", "dueAt": 1000, "status": "pending",
		}},
	})
	failing.updateClaimedErr = errors.New("claim db down")
	failExecutor := &fakeExecutor{}
	claimed, err := RunDueActions(ctx, ActionDeps{Store: failing, Executor: failExecutor, Clock: clock})
	if err == nil || err.Error() != "claim db down" || claimed != 0 {
		t.Fatalf("claim error = %d %v", claimed, err)
	}
	if doc.String(doc.Map(doc.Array(failing.stored("pending"), "actions")[0]), "status") != "pending" ||
		len(failExecutor.snapshotRequests()) != 0 {
		t.Fatal("pre-claim DB failure must leave the action pending with no side effect")
	}
}
