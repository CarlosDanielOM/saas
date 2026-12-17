package goals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func i64Ptr(value int64) *int64 { return &value }

func actionTextCalls(executor *fakeActionExecutor, text string) int {
	count := 0
	for _, call := range executor.calls {
		if call.text == text {
			count++
		}
	}
	return count
}

func TestSettleFixedActionsOnceAndErrors(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	channel := "channel"
	store := newFakeStore()
	store.users[channel] = "pro"
	store.seedGoalSet(channel, 1, []Goal{
		{
			ID: "fixed-ok", Name: "Fixed ok", Metric: GoalMetricFollows, Mode: GoalModeFixed, Target: 10,
			CreatedAt: now - 10_000, StartsAt: now - 10_000, EndsAt: i64Ptr(now - 1000),
			Actions: &GoalActions{Completion: &GoalAction{Type: GoalActionMessage, Text: "Done $(upper ok)"}},
		},
		{
			ID: "missed", Name: "Missed", Metric: GoalMetricFollows, Mode: GoalModeFixed, Target: 10,
			CreatedAt: now - 20_000, StartsAt: now - 20_000, EndsAt: i64Ptr(now - 1),
			Actions: &GoalActions{Failure: &GoalAction{Type: GoalActionMessage, Text: "Missed"}},
		},
		{
			ID: "delivery-error", Name: "Error", Metric: GoalMetricFollows, Mode: GoalModeFixed, Target: 10,
			CreatedAt: now - 20_000, StartsAt: now - 20_000, EndsAt: i64Ptr(now - 1),
			Actions: &GoalActions{Failure: &GoalAction{Type: GoalActionMessage, Text: "boom"}},
		},
		{
			ID: "ast-action", Name: "AST", Metric: GoalMetricFollows, Mode: GoalModeFixed, Target: 10,
			CreatedAt: now - 20_000, StartsAt: now - 20_000, EndsAt: i64Ptr(now - 1),
			Actions: &GoalActions{Completion: &GoalAction{Type: GoalActionAST, Text: "$(upper ok)"}},
		},
		{
			ID: "stale", Name: "Stale", Metric: GoalMetricFollows, Mode: GoalModeTotal, Target: 10,
			CreatedAt: now - 20_000, StartsAt: now - 20_000,
			Actions: &GoalActions{Completion: &GoalAction{Type: GoalActionMessage, Text: "never"}},
		},
	}, map[string]GoalOutcome{
		"stale": {Phase: GoalPhaseCompleted, Sequence: 1, At: now - 310_000, ActionStatus: GoalActionRunning},
	}, nil, nil)
	store.addContribution("ok-contrib", Contribution{Channel: channel, Goal: "fixed-ok", OccurredAt: now - 2000, Amount: 10})
	store.addContribution("ast-contrib", Contribution{Channel: channel, Goal: "ast-action", OccurredAt: now - 2000, Amount: 10})
	store.addContribution("stale-contrib", Contribution{Channel: channel, Goal: "stale", OccurredAt: now - 2000, Amount: 10})
	client, executor, _, logger := newGoalTestClient(store, now)
	executor.fail["boom"] = errors.New("send failed")

	if err := client.SettleGoalChannelAt(ctx, channel, now); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "Done $(upper ok)") != 1 {
		t.Fatalf("literal completion call = %#v", executor.calls)
	}
	if actionTextCalls(executor, "Missed") != 1 || actionTextCalls(executor, "boom") != 1 || actionTextCalls(executor, "never") != 0 {
		t.Fatalf("calls after first settle = %#v", executor.calls)
	}
	astCalls := 0
	for _, call := range executor.calls {
		if call.kind == "ast" {
			astCalls++
			if call.plan != GoalPlanPro || call.goalID != "ast-action" || call.text != "$(upper ok)" || call.channelID != channel {
				t.Fatalf("AST call = %#v", call)
			}
		}
	}
	if astCalls != 1 {
		t.Fatalf("AST calls = %d, want 1: %#v", astCalls, executor.calls)
	}
	if len(logger.entries) != 1 || logger.entries[0].message != "Goal action failed" ||
		logger.entries[0].fields["goal"] != "delivery-error" || logger.entries[0].fields["sequence"] != int64(1) ||
		logger.entries[0].fields["channel"] != channel {
		t.Fatalf("logs = %#v", logger.entries)
	}
	state, err := store.FindGoalSet(ctx, channel)
	if err != nil {
		t.Fatal(err)
	}
	if state.Outcomes["fixed-ok"].Phase != GoalPhaseCompleted || state.Outcomes["fixed-ok"].ActionStatus != GoalActionFinished ||
		state.Outcomes["fixed-ok"].Sequence != 1 {
		t.Fatalf("fixed outcome = %#v", state.Outcomes["fixed-ok"])
	}
	if state.Outcomes["missed"].Phase != GoalPhaseFailed || state.Outcomes["missed"].ActionStatus != GoalActionFinished {
		t.Fatalf("missed outcome = %#v", state.Outcomes["missed"])
	}
	if state.Outcomes["delivery-error"].ActionStatus != GoalActionError {
		t.Fatalf("delivery error outcome = %#v", state.Outcomes["delivery-error"])
	}
	if state.Outcomes["stale"].ActionStatus != GoalActionRunning {
		t.Fatalf("stale outcome mutated = %#v", state.Outcomes["stale"])
	}
	snapshot, err := client.GoalSnapshot(ctx, channel, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, goal := range snapshot.Goals {
		if goal.ID == "stale" && (goal.Outcome == nil || goal.Outcome.ActionStatus != GoalActionUnknown) {
			t.Fatalf("stale snapshot outcome = %#v", goal.Outcome)
		}
	}

	// Second settle never repeats actions or rewrites finished outcomes.
	beforeCalls := len(executor.calls)
	if err := client.SettleGoalChannelAt(ctx, channel, now+5000); err != nil {
		t.Fatal(err)
	}
	if len(executor.calls) != beforeCalls {
		t.Fatalf("actions repeated: before=%d after=%d", beforeCalls, len(executor.calls))
	}
	state, _ = store.FindGoalSet(ctx, channel)
	if state.Outcomes["fixed-ok"].Sequence != 1 || actionTextCalls(executor, "boom") != 1 {
		t.Fatalf("repeated transitions: %#v", state.Outcomes)
	}
}

func TestSettleRollingExpiryFailureAndRecovery(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	channel := "channel"
	store := newFakeStore()
	store.users[channel] = "pro"
	rolling := Goal{
		ID: "roll", Name: "Rolling", Metric: GoalMetricFollows, Mode: GoalModeRolling, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, WindowSeconds: i64Ptr(60),
		Actions: &GoalActions{
			Completion: &GoalAction{Type: GoalActionMessage, Text: "reached"},
			Failure:    &GoalAction{Type: GoalActionMessage, Text: "slipped"},
		},
	}
	store.seedGoalSet(channel, 1, []Goal{rolling}, nil, nil, nil)
	store.addContribution("c1", Contribution{Channel: channel, Goal: "roll", OccurredAt: now, Amount: 10})
	client, executor, _, _ := newGoalTestClient(store, now)
	if err := client.SettleGoalChannelAt(ctx, channel, now); err != nil {
		t.Fatal(err)
	}
	if err := client.SettleGoalChannelAt(ctx, channel, now); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "reached") != 1 || len(executor.calls) != 1 {
		t.Fatalf("completion calls = %#v", executor.calls)
	}
	// Expiry happens without any new event.
	if err := client.SettleGoalChannelAt(ctx, channel, now+61_000); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "slipped") != 1 || len(executor.calls) != 2 {
		t.Fatalf("failure calls = %#v", executor.calls)
	}
	if err := client.SettleGoalChannelAt(ctx, channel, now+61_000); err != nil {
		t.Fatal(err)
	}
	if len(executor.calls) != 2 {
		t.Fatalf("failure repeated: %#v", executor.calls)
	}
	state, _ := store.FindGoalSet(ctx, channel)
	if state.Outcomes["roll"].Phase != GoalPhaseFailed || state.Outcomes["roll"].Sequence != 2 || state.Outcomes["roll"].ActionStatus != GoalActionFinished {
		t.Fatalf("rolling failed outcome = %#v", state.Outcomes["roll"])
	}
	// A new contribution recovers the rolling goal.
	store.addContribution("c2", Contribution{Channel: channel, Goal: "roll", OccurredAt: now + 61_000, Amount: 10})
	if err := client.SettleGoalChannelAt(ctx, channel, now+61_000); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "reached") != 2 || len(executor.calls) != 3 {
		t.Fatalf("recovery calls = %#v", executor.calls)
	}
	state, _ = store.FindGoalSet(ctx, channel)
	if state.Outcomes["roll"].Phase != GoalPhaseCompleted || state.Outcomes["roll"].Sequence != 3 || state.Outcomes["roll"].ActionStatus != GoalActionFinished {
		t.Fatalf("rolling recovered outcome = %#v", state.Outcomes["roll"])
	}
}

func TestSettleRollingNoEventsNeverFails(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	channel := "channel"
	store := newFakeStore()
	store.users[channel] = "pro"
	rolling := Goal{
		ID: "roll", Name: "Rolling", Metric: GoalMetricFollows, Mode: GoalModeRolling, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, WindowSeconds: i64Ptr(60),
		Actions: &GoalActions{Failure: &GoalAction{Type: GoalActionMessage, Text: "slipped"}},
	}
	store.seedGoalSet(channel, 1, []Goal{rolling}, nil, nil, nil)
	client, executor, _, _ := newGoalTestClient(store, now)
	if err := client.SettleGoalChannelAt(ctx, channel, now+120_000); err != nil {
		t.Fatal(err)
	}
	if len(executor.calls) != 0 {
		t.Fatalf("rolling goal without prior completion never fails: %#v", executor.calls)
	}
}

func TestSettleMonthlyCatchUpSuppressionAndCurrentCompletion(t *testing.T) {
	ctx := context.Background()
	jan := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	feb := time.Date(2026, 2, 1, 1, 0, 0, 0, time.UTC).UnixMilli()
	channel := "monthly"
	store := newFakeStore()
	store.users[channel] = "pro"
	monthly := Goal{
		ID: "m", Name: "Monthly", Metric: GoalMetricFollows, Mode: GoalModeMonthly, Target: 2,
		CreatedAt: jan, StartsAt: jan, TimeZone: "UTC",
		Actions: &GoalActions{
			Completion: &GoalAction{Type: GoalActionMessage, Text: "month complete"},
			Failure:    &GoalAction{Type: GoalActionMessage, Text: "month failed"},
		},
	}
	store.seedGoalSet(channel, 1, []Goal{monthly}, nil, map[string]string{"m": "2026-01"}, nil)
	client, executor, _, _ := newGoalTestClient(store, feb)

	if err := client.SettleGoalChannelAt(ctx, channel, feb); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "month failed") != 1 || len(executor.calls) != 1 {
		t.Fatalf("january catch-up calls = %#v", executor.calls)
	}
	state, _ := store.FindGoalSet(ctx, channel)
	if state.MonthlyCursors["m"] != "2026-02" {
		t.Fatalf("cursor = %q", state.MonthlyCursors["m"])
	}
	if outcome := state.Outcomes["m:2026-01"]; outcome.Phase != GoalPhaseFailed || outcome.Sequence != 1 || outcome.ActionStatus != GoalActionFinished {
		t.Fatalf("january outcome = %#v", outcome)
	}
	if err := client.SettleGoalChannelAt(ctx, channel, feb); err != nil {
		t.Fatal(err)
	}
	if len(executor.calls) != 1 {
		t.Fatalf("catch-up repeated: %#v", executor.calls)
	}
	store.addContribution("feb-contrib", Contribution{Channel: channel, Goal: "m", OccurredAt: feb + 100, Amount: 2})
	if err := client.SettleGoalChannelAt(ctx, channel, feb+200); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "month complete") != 1 || len(executor.calls) != 2 {
		t.Fatalf("february completion calls = %#v", executor.calls)
	}
	state, _ = store.FindGoalSet(ctx, channel)
	if outcome := state.Outcomes["m:2026-02"]; outcome.Phase != GoalPhaseCompleted || outcome.Sequence != 1 || outcome.ActionStatus != GoalActionFinished {
		t.Fatalf("february outcome = %#v", outcome)
	}
	if err := client.SettleGoalChannelAt(ctx, channel, feb+300); err != nil {
		t.Fatal(err)
	}
	if len(executor.calls) != 2 {
		t.Fatalf("february completion repeated: %#v", executor.calls)
	}

	// Historical catch-up records only the previous month's action.
	catchupChannel := "catchup"
	store.users[catchupChannel] = "pro"
	catchup := Goal{
		ID: "m2", Name: "Catchup", Metric: GoalMetricFollows, Mode: GoalModeMonthly, Target: 2,
		CreatedAt: jan, StartsAt: jan, TimeZone: "UTC",
		Actions: &GoalActions{
			Completion: &GoalAction{Type: GoalActionMessage, Text: "caught up"},
			Failure:    &GoalAction{Type: GoalActionMessage, Text: "old failed"},
		},
	}
	store.seedGoalSet(catchupChannel, 1, []Goal{catchup}, nil, map[string]string{"m2": "2026-01"}, nil)
	client2, executor2, _, _ := newGoalTestClient(store, time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC).UnixMilli())
	march := time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC).UnixMilli()
	if err := client2.SettleGoalChannelAt(ctx, catchupChannel, march); err != nil {
		t.Fatal(err)
	}
	state, _ = store.FindGoalSet(ctx, catchupChannel)
	if state.MonthlyCursors["m2"] != "2026-02" {
		t.Fatalf("catch-up cursor = %q", state.MonthlyCursors["m2"])
	}
	if outcome := state.Outcomes["m2:2026-01"]; outcome.Phase != GoalPhaseFailed || outcome.ActionSuppressed != GoalSuppressedHistoricalCatchup || outcome.ActionStatus != GoalActionNone {
		t.Fatalf("suppressed outcome = %#v", outcome)
	}
	if len(executor2.calls) != 0 {
		t.Fatalf("historical catch-up ran an action: %#v", executor2.calls)
	}
	if err := client2.SettleGoalChannelAt(ctx, catchupChannel, march); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor2, "old failed") != 1 || len(executor2.calls) != 1 {
		t.Fatalf("previous-month action calls = %#v", executor2.calls)
	}
	state, _ = store.FindGoalSet(ctx, catchupChannel)
	if state.MonthlyCursors["m2"] != "2026-03" || state.Outcomes["m2:2026-02"].ActionStatus != GoalActionFinished {
		t.Fatalf("second catch-up state = %#v", state)
	}
	if err := client2.SettleGoalChannelAt(ctx, catchupChannel, march); err != nil {
		t.Fatal(err)
	}
	if len(executor2.calls) != 1 {
		t.Fatalf("catch-up action repeated: %#v", executor2.calls)
	}

	// Existing previous outcome advances the cursor without rewriting it.
	existingChannel := "existing"
	store.users[existingChannel] = "pro"
	existingGoal := catchup
	existingGoal.ID = "m3"
	existingOutcome := GoalOutcome{Phase: GoalPhaseCompleted, Sequence: 1, At: jan + 1000, ActionStatus: GoalActionFinished}
	store.seedGoalSet(existingChannel, 1, []Goal{existingGoal}, map[string]GoalOutcome{"m3:2026-01": existingOutcome}, map[string]string{"m3": "2026-01"}, nil)
	client3, executor3, _, _ := newGoalTestClient(store, march)
	if err := client3.SettleGoalChannelAt(ctx, existingChannel, march); err != nil {
		t.Fatal(err)
	}
	state, _ = store.FindGoalSet(ctx, existingChannel)
	if state.MonthlyCursors["m3"] != "2026-02" || state.Outcomes["m3:2026-01"].At != existingOutcome.At {
		t.Fatalf("previous outcome cursor advance = %#v %#v", state.MonthlyCursors, state.Outcomes)
	}
	if len(executor3.calls) != 0 {
		t.Fatalf("previous outcome branch ran action: %#v", executor3.calls)
	}
}

func TestSettleMonthlyRevisionFence(t *testing.T) {
	ctx := context.Background()
	jan := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	feb := time.Date(2026, 2, 1, 1, 0, 0, 0, time.UTC).UnixMilli()
	channel := "fenced"
	store := newFakeStore()
	store.users[channel] = "pro"
	monthly := Goal{
		ID: "m", Name: "Monthly", Metric: GoalMetricFollows, Mode: GoalModeMonthly, Target: 2,
		CreatedAt: jan, StartsAt: jan, TimeZone: "UTC",
		Actions: &GoalActions{Failure: &GoalAction{Type: GoalActionMessage, Text: "failed"}},
	}
	store.seedGoalSet(channel, 2, []Goal{monthly}, nil, map[string]string{"m": "2026-01"}, nil)
	client, executor, _, _ := newGoalTestClient(store, feb)
	armed := true
	store.updateHook = func(filter, update bson.M) (bool, bool, error) {
		if armed {
			if _, ok := filter["outcomes.m:2026-01.sequence"]; ok {
				armed = false
				doc := store.goalSets[channel]
				doc["revision"] = float64(3)
			}
		}
		return false, false, nil
	}
	if err := client.SettleGoalChannelAt(ctx, channel, feb); err != nil {
		t.Fatal(err)
	}
	state, _ := store.FindGoalSet(ctx, channel)
	if state.MonthlyCursors["m"] != "2026-01" || len(state.Outcomes) != 0 {
		t.Fatalf("stale revision advanced state: %#v %#v", state.MonthlyCursors, state.Outcomes)
	}
	if len(executor.calls) != 0 {
		t.Fatalf("lost claim ran action: %#v", executor.calls)
	}
	if err := client.SettleGoalChannelAt(ctx, channel, feb); err != nil {
		t.Fatal(err)
	}
	state, _ = store.FindGoalSet(ctx, channel)
	if state.MonthlyCursors["m"] != "2026-02" || state.Outcomes["m:2026-01"].ActionStatus != GoalActionFinished {
		t.Fatalf("recovered state = %#v %#v", state.MonthlyCursors, state.Outcomes)
	}
	if actionTextCalls(executor, "failed") != 1 {
		t.Fatalf("actions = %#v", executor.calls)
	}
}

func storedTwitchGoal(id string, typ TwitchGoalType, current, target int64, now int64) TwitchGoal {
	return TwitchGoal{
		ID: id, Type: typ, Description: "Goal " + id, Current: current, Target: target,
		StartedAt: twitchISO(-7_200_000), Phase: TwitchGoalPhaseActive,
	}
}

func TestSettleTwitchGoalsRulesAndSuppression(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	channel := "twitch"
	store := newFakeStore()
	store.users[channel] = "pro"
	rule := TwitchGoalRule{
		Type: "follow",
		Completion: &TwitchGoalAction{
			GoalAction: GoalAction{Type: GoalActionMessage, Text: "We did it!"}, ArmedAt: now - 3_600_000,
		},
		Failure: &TwitchGoalAction{
			GoalAction: GoalAction{Type: GoalActionMessage, Text: "Next time"}, ArmedAt: now - 3_600_000,
		},
	}
	store.seedGoalSet(channel, 5, []Goal{}, map[string]GoalOutcome{
		"twitch:old": {Phase: GoalPhaseCompleted, Sequence: 1, At: now - 31*86_400_000, ActionStatus: GoalActionFinished},
		"g:2026-01":  {Phase: GoalPhaseFailed, Sequence: 1, At: 0, ActionStatus: GoalActionNone},
	}, map[string]string{}, []TwitchGoalRule{rule})
	g1 := storedTwitchGoal("g1", "follow", 500, 500, now)
	g1.ReachedAt = ptrString(twitchISO(-60_000))
	g1.ReachedBy = "event"
	g1.SeenBelow = true
	g2 := storedTwitchGoal("g2", "follow", 300, 500, now)
	g2.Phase = TwitchGoalPhaseEnded
	achievedFalse := false
	g2.Achieved = &achievedFalse
	g2.EndedAt = ptrString(twitchISO(-30_000))
	g2.SeenBelow = true
	g3 := storedTwitchGoal("g3", "follow", 500, 500, now)
	g3.ReachedAt = ptrString(twitchISO(-60_000))
	g3.ReachedBy = "baseline"
	g3.SeenBelow = true
	g4 := storedTwitchGoal("g4", "follow", 500, 500, now)
	g4.ReachedAt = ptrString(twitchISO(-7_200_000))
	g4.ReachedBy = "event"
	g4.SeenBelow = true
	g5 := storedTwitchGoal("g5", "follow", 300, 500, now)
	g5.Phase = TwitchGoalPhaseEnded
	g5.Achieved = &achievedFalse
	g5.EndedAt = ptrString(twitchISO(-30_000))
	g5.AboveSeenAt = ptrString(twitchISO(-90_000))
	store.twitchStates[channel+":twitchgoals"] = LiveStateDocument{
		ID: channel + ":twitchgoals", Revision: 1,
		State: &StoredTwitchGoals{Goals: []TwitchGoal{g1, g2, g3, g4, g5}, Receipts: []string{}, Access: "ok"},
	}
	client, executor, _, _ := newGoalTestClient(store, now)
	if err := client.SettleGoalChannelAt(ctx, channel, now); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "We did it!") != 1 || actionTextCalls(executor, "Next time") != 1 || len(executor.calls) != 2 {
		t.Fatalf("twitch action calls = %#v", executor.calls)
	}
	state, _ := store.FindGoalSet(ctx, channel)
	if _, ok := state.Outcomes["twitch:old"]; ok {
		t.Fatal("old twitch outcome not pruned")
	}
	if _, ok := state.Outcomes["g:2026-01"]; !ok {
		t.Fatal("own goal outcome pruned")
	}
	if outcome := state.Outcomes["twitch:g1"]; outcome.Phase != GoalPhaseCompleted || outcome.ActionStatus != GoalActionFinished || outcome.Sequence != 1 {
		t.Fatalf("g1 outcome = %#v", outcome)
	}
	if outcome := state.Outcomes["twitch:g2"]; outcome.Phase != GoalPhaseFailed || outcome.ActionStatus != GoalActionFinished {
		t.Fatalf("g2 outcome = %#v", outcome)
	}
	if outcome := state.Outcomes["twitch:g3"]; outcome.Phase != GoalPhaseCompleted || outcome.ActionStatus != GoalActionNone || outcome.ActionSuppressed != GoalSuppressedNotSeen {
		t.Fatalf("g3 outcome = %#v", outcome)
	}
	if _, ok := state.Outcomes["twitch:g4"]; ok {
		t.Fatal("g4 saved after reach must not record/run")
	}
	if _, ok := state.Outcomes["twitch:g5"]; ok {
		t.Fatal("helix-seen reach blocks unreached failure")
	}
	if err := client.SettleGoalChannelAt(ctx, channel, now); err != nil {
		t.Fatal(err)
	}
	if len(executor.calls) != 2 {
		t.Fatalf("twitch actions repeated: %#v", executor.calls)
	}

	// Premium on Free is recorded without running.
	freeChannel := "twitch-free"
	store.users[freeChannel] = "free"
	freeRule := TwitchGoalRule{
		Type: "new_bit",
		Completion: &TwitchGoalAction{
			GoalAction: GoalAction{Type: GoalActionMessage, Text: "Bits!"}, ArmedAt: now - 3_600_000,
		},
	}
	store.seedGoalSet(freeChannel, 1, []Goal{}, nil, map[string]string{}, []TwitchGoalRule{freeRule})
	bitsGoal := storedTwitchGoal("b", "new_bit", 1000, 1000, now)
	bitsGoal.ReachedAt = ptrString(twitchISO(-60_000))
	bitsGoal.ReachedBy = "event"
	bitsGoal.SeenBelow = true
	store.twitchStates[freeChannel+":twitchgoals"] = LiveStateDocument{
		ID: freeChannel + ":twitchgoals", Revision: 1,
		State: &StoredTwitchGoals{Goals: []TwitchGoal{bitsGoal}, Receipts: []string{}, Access: "ok"},
	}
	freeClient, freeExecutor, _, _ := newGoalTestClient(store, now)
	if err := freeClient.SettleGoalChannelAt(ctx, freeChannel, now); err != nil {
		t.Fatal(err)
	}
	if len(freeExecutor.calls) != 0 {
		t.Fatalf("free plan ran premium Twitch action: %#v", freeExecutor.calls)
	}
	freeState, _ := store.FindGoalSet(ctx, freeChannel)
	if outcome := freeState.Outcomes["twitch:b"]; outcome.Phase != GoalPhaseCompleted || outcome.ActionStatus != GoalActionNone || outcome.ActionSuppressed != GoalSuppressedPlan {
		t.Fatalf("free premium outcome = %#v", outcome)
	}

	// A historical Twitch action (older than six hours) is recorded but not run.
	staleChannel := "twitch-stale"
	store.users[staleChannel] = "pro"
	staleRule := TwitchGoalRule{
		Type: "follow",
		Completion: &TwitchGoalAction{
			GoalAction: GoalAction{Type: GoalActionMessage, Text: "Stale"}, ArmedAt: now - 8*3_600_000,
		},
	}
	store.seedGoalSet(staleChannel, 1, []Goal{}, nil, map[string]string{}, []TwitchGoalRule{staleRule})
	staleGoal := storedTwitchGoal("s", "follow", 500, 500, now)
	staleGoal.ReachedAt = ptrString(twitchISO(-7 * 3_600_000))
	staleGoal.ReachedBy = "event"
	staleGoal.SeenBelow = true
	store.twitchStates[staleChannel+":twitchgoals"] = LiveStateDocument{
		ID: staleChannel + ":twitchgoals", Revision: 1,
		State: &StoredTwitchGoals{Goals: []TwitchGoal{staleGoal}, Receipts: []string{}, Access: "ok"},
	}
	staleClient, staleExecutor, _, _ := newGoalTestClient(store, now)
	if err := staleClient.SettleGoalChannelAt(ctx, staleChannel, now); err != nil {
		t.Fatal(err)
	}
	if len(staleExecutor.calls) != 0 {
		t.Fatalf("stale Twitch action ran: %#v", staleExecutor.calls)
	}
	staleState, _ := store.FindGoalSet(ctx, staleChannel)
	if outcome := staleState.Outcomes["twitch:s"]; outcome.ActionSuppressed != GoalSuppressedHistoricalCatchup || outcome.ActionStatus != GoalActionNone {
		t.Fatalf("stale outcome = %#v", outcome)
	}
}

func TestSettleTwitchGoalRevisionFenceAndDeliveryFailure(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	channel := "twitch-race"
	store := newFakeStore()
	store.users[channel] = "pro"
	rule := TwitchGoalRule{
		Type: "follow",
		Completion: &TwitchGoalAction{
			GoalAction: GoalAction{Type: GoalActionMessage, Text: "go"}, ArmedAt: now - 3_600_000,
		},
	}
	store.seedGoalSet(channel, 5, []Goal{}, nil, map[string]string{}, []TwitchGoalRule{rule})
	goal := storedTwitchGoal("g", "follow", 500, 500, now)
	goal.ReachedAt = ptrString(twitchISO(-60_000))
	goal.ReachedBy = "event"
	goal.SeenBelow = true
	store.twitchStates[channel+":twitchgoals"] = LiveStateDocument{
		ID: channel + ":twitchgoals", Revision: 1,
		State: &StoredTwitchGoals{Goals: []TwitchGoal{goal}, Receipts: []string{}, Access: "ok"},
	}
	client, executor, _, _ := newGoalTestClient(store, now)
	armed := true
	store.updateHook = func(filter, update bson.M) (bool, bool, error) {
		if armed {
			if _, ok := filter["outcomes.twitch:g.sequence"]; ok {
				armed = false
				doc := store.goalSets[channel]
				doc["revision"] = float64(6)
			}
		}
		return false, false, nil
	}
	if err := client.SettleGoalChannelAt(ctx, channel, now); err != nil {
		t.Fatal(err)
	}
	if len(executor.calls) != 0 {
		t.Fatalf("lost Twitch claim ran action: %#v", executor.calls)
	}
	state, _ := store.FindGoalSet(ctx, channel)
	if _, ok := state.Outcomes["twitch:g"]; ok {
		t.Fatalf("lost Twitch claim wrote outcome: %#v", state.Outcomes)
	}
	if err := client.SettleGoalChannelAt(ctx, channel, now+5000); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(executor, "go") != 1 || len(executor.calls) != 1 {
		t.Fatalf("Twitch retry calls = %#v", executor.calls)
	}

	// Delivery failure records error and never repeats.
	failChannel := "twitch-fail"
	store.users[failChannel] = "pro"
	failRule := TwitchGoalRule{
		Type: "follow",
		Completion: &TwitchGoalAction{
			GoalAction: GoalAction{Type: GoalActionMessage, Text: "broken"}, ArmedAt: now - 3_600_000,
		},
	}
	store.seedGoalSet(failChannel, 1, []Goal{}, nil, map[string]string{}, []TwitchGoalRule{failRule})
	failGoal := storedTwitchGoal("f", "follow", 500, 500, now)
	failGoal.ReachedAt = ptrString(twitchISO(-60_000))
	failGoal.ReachedBy = "event"
	failGoal.SeenBelow = true
	store.twitchStates[failChannel+":twitchgoals"] = LiveStateDocument{
		ID: failChannel + ":twitchgoals", Revision: 1,
		State: &StoredTwitchGoals{Goals: []TwitchGoal{failGoal}, Receipts: []string{}, Access: "ok"},
	}
	failClient, failExecutor, _, failLogger := newGoalTestClient(store, now)
	failExecutor.fail["broken"] = errors.New("delivery failed")
	if err := failClient.SettleGoalChannelAt(ctx, failChannel, now); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(failExecutor, "broken") != 1 {
		t.Fatalf("fail calls = %#v", failExecutor.calls)
	}
	failState, _ := store.FindGoalSet(ctx, failChannel)
	if failState.Outcomes["twitch:f"].ActionStatus != GoalActionError {
		t.Fatalf("failed delivery outcome = %#v", failState.Outcomes["twitch:f"])
	}
	if len(failLogger.entries) == 0 || failLogger.entries[0].message != "Goal action failed" || failLogger.entries[0].fields["goal"] != "twitch-follow" {
		t.Fatalf("delivery failure logs = %#v", failLogger.entries)
	}
	if err := failClient.SettleGoalChannelAt(ctx, failChannel, now+5000); err != nil {
		t.Fatal(err)
	}
	if actionTextCalls(failExecutor, "broken") != 1 {
		t.Fatalf("failed delivery repeated: %#v", failExecutor.calls)
	}
}

func TestSettleGoalsLoopErrorsAndCancellation(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	store := newFakeStore()
	for _, channel := range []string{"a", "b"} {
		store.users[channel] = "pro"
	}
	goalA := Goal{ID: "a", Name: "A", Metric: GoalMetricFollows, Mode: GoalModeTotal, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{}}
	goalB := Goal{ID: "b", Name: "B", Metric: GoalMetricFollows, Mode: GoalModeTotal, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{}}
	store.seedGoalSet("a", 1, []Goal{goalA}, nil, nil, nil)
	store.seedGoalSet("b", 1, []Goal{goalB}, nil, nil, nil)
	client, _, _, logger := newGoalTestClient(store, now)
	store.failOn("ReadTwitchState", errors.New("twitch down"))
	// Snapshot swallows Twitch read failures, so force a per-channel failure via FindGoalSet.
	store.failOn("FindGoalSet", errors.New("state down"))
	visited, err := client.SettleGoals(ctx)
	if err != nil {
		t.Fatalf("per-channel failures should not fail the pass: %v", err)
	}
	if visited != 2 {
		t.Fatalf("visited = %d, want 2", visited)
	}
	if len(logger.entries) != 2 {
		t.Fatalf("per-channel logs = %#v", logger.entries)
	}
	for _, entry := range logger.entries {
		if entry.message != "Goal evaluation failed" || entry.fields["channel"] == nil {
			t.Fatalf("per-channel log = %#v", entry)
		}
	}
	delete(store.fail, "FindGoalSet")
	delete(store.fail, "ReadTwitchState")

	// Cursor iteration provider error propagates.
	store.failOn("ForEachGoalChannel", errors.New("cursor failed"))
	if _, err := client.SettleGoals(ctx); err == nil || !strings.Contains(err.Error(), "cursor failed") {
		t.Fatalf("cursor error = %v", err)
	}
	delete(store.fail, "ForEachGoalChannel")

	// Cancellation propagates to the loop for graceful shutdown.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := client.SettleGoals(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled SettleGoals error = %v", err)
	}

	// SettleGoalChannelAt returns provider errors to its caller.
	store.failOn("FindGoalProgress", errors.New("progress down"))
	client2, _, _, _ := newGoalTestClient(store, now)
	if err := client2.SettleGoalChannelAt(ctx, "a", now); err == nil || !strings.Contains(err.Error(), "progress down") {
		t.Fatalf("progress error = %v", err)
	}
	delete(store.fail, "FindGoalProgress")

	// UpdateGoalSet errors propagate through finish/claim updates.
	store.failOn("UpdateGoalSet", errors.New("update down"))
	client3, _, _, _ := newGoalTestClient(store, now)
	rawA := store.goalSets["a"]
	rawA["outcomes"] = bson.M{}
	// Make channel a due by fixing a reached contribution.
	store.addContribution("a-contrib", Contribution{Channel: "a", Goal: "a", OccurredAt: now - 100, Amount: 10})
	if err := client3.SettleGoalChannelAt(ctx, "a", now); err == nil || !strings.Contains(err.Error(), "update down") {
		t.Fatalf("update error = %v", err)
	}
}
