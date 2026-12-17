package goals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func testNowMs() int64 {
	return time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC).UnixMilli()
}

func currencyGoalForTest(id string, createdAt, target int64) Goal {
	actions := &GoalActions{}
	return Goal{
		ID:        id,
		Name:      "Support",
		Metric:    GoalMetricCurrency,
		Mode:      GoalModeTotal,
		Target:    target,
		CreatedAt: createdAt,
		StartsAt:  createdAt,
		Actions:   actions,
		Currency: &GoalCurrency{
			Code:              "USD",
			BitValue:          1,
			SubscriptionValue: 175,
			Items: []GoalCurrencyItem{
				{Key: "streamloots_chest", UnitAmount: 250, FeeBasisPoints: 1000},
			},
		},
	}
}

func TestApplyChannelGoalEventContributionsAndFilters(t *testing.T) {
	now := testNowMs()
	channel := "channel"
	store := newFakeStore()
	store.users[channel] = "pro"
	goal := currencyGoalForTest("g", now-10_000, 25_000)
	store.seedGoalSet(channel, 1, []Goal{goal}, nil, nil, nil)
	client, _, publisher, _ := newGoalTestClient(store, now)
	ctx := context.Background()
	expires := time.UnixMilli(now + 3_600_000).UTC()

	apply := func(eventType, eventKey string, occurredAt int64, raw map[string]any, original string) error {
		return client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, eventKey, eventType, original,
			time.UnixMilli(occurredAt).UTC(), time.UnixMilli(occurredAt).UTC(), expires, raw)
	}
	if err := apply("channel.bits.received", "bits", now-1000, map[string]any{"bits": float64(250)}, "channel.bits.use"); err != nil {
		t.Fatal(err)
	}
	if err := apply("channel.bits.received", "bits", now-1000, map[string]any{"bits": float64(250)}, "channel.bits.use"); err != nil {
		t.Fatalf("duplicate event error: %v", err)
	}
	if err := apply("channel.subscription.gifted", "gifts", now-1000, map[string]any{"total": float64(3)}, "channel.subscription.gift"); err != nil {
		t.Fatal(err)
	}
	if err := apply("channel.subscription.received", "gift-one", now-1000, map[string]any{"is_gift": true}, "channel.subscribe"); err != nil {
		t.Fatal(err)
	}
	if err := apply("channel.subscription.received", "sub", now-1000, map[string]any{"is_gift": false}, "channel.subscribe"); err != nil {
		t.Fatal(err)
	}
	if err := apply("channel.follow.received", "follow", now-1000, map[string]any{}, "channel.follow"); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != 3 {
		t.Fatalf("contributions = %d, want 3: %#v", len(store.contributions), store.contributions)
	}
	snapshot, err := client.GoalSnapshot(ctx, channel, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Goals) != 1 || snapshot.Goals[0].Current != 950 {
		t.Fatalf("current = %#v, want 950", snapshot.Goals)
	}
	if len(publisher.calls) != 4 {
		t.Fatalf("widget refreshes = %d, want 4 (duplicate deliveries still insert idempotently and refresh): %#v", len(publisher.calls), publisher.calls)
	}
	if publisher.calls[0].channel != channel || publisher.calls[0].timestamp != now {
		t.Fatalf("publisher call = %#v", publisher.calls[0])
	}

	// Ignored paths never write or refresh.
	before := len(store.contributions)
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub-test", channel, "test-source", "channel.bits.received", "channel.cheer",
		time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-1000).UTC(), expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", "other", "other-channel", "channel.bits.received", "channel.bits.use",
		time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-1000).UTC(), expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "expired", "channel.bits.received", "channel.bits.use",
		time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-1), map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "journaled-early", "channel.bits.received", "channel.bits.use",
		time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-20_000), expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "future", "channel.bits.received", "channel.bits.use",
		time.UnixMilli(now+1000).UTC(), time.UnixMilli(now-1000).UTC(), expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "unknown-type", "channel.other", "channel.other",
		time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-1000).UTC(), expires, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != before {
		t.Fatalf("ignored events wrote contributions: before=%d after=%d", before, len(store.contributions))
	}
	// object(event.payload.event) is evaluated before the type switch.
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "bad-payload", "channel.other", "channel.other",
		time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-1000).UTC(), expires, nil); err == nil {
		t.Fatal("non-object payload.event must fail")
	} else {
		requireGoalErrorCode(t, err, "invalid")
	}
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "bad-bits", "channel.bits.received", "channel.bits.use",
		time.UnixMilli(now-1000).UTC(), time.UnixMilli(now-1000).UTC(), expires, map[string]any{"bits": float64(0)}); err == nil {
		t.Fatal("invalid bits must fail")
	}
}

func TestApplyChannelGoalEventLegacyBitsRollingAndCurrencyZero(t *testing.T) {
	now := testNowMs()
	channel := "channel"
	store := newFakeStore()
	store.users[channel] = "free"
	bitsGoal := Goal{
		ID: "bits", Name: "Bits", Metric: GoalMetricBits, Mode: GoalModeTotal, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{},
	}
	rollingGoal := Goal{
		ID: "roll", Name: "Roll", Metric: GoalMetricFollows, Mode: GoalModeRolling, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{},
		WindowSeconds: func() *int64 { v := int64(60); return &v }(),
	}
	zeroChannel := "zero-channel"
	store.users[zeroChannel] = "free"
	zeroGoal := Goal{
		ID: "zero", Name: "Zero", Metric: GoalMetricCurrency, Mode: GoalModeTotal, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{},
		Currency: &GoalCurrency{Code: "USD", BitValue: 0, SubscriptionValue: 0,
			Items: []GoalCurrencyItem{{Key: "chest", UnitAmount: 250, FeeBasisPoints: 1000}}},
	}
	store.seedGoalSet(zeroChannel, 1, []Goal{zeroGoal}, nil, nil, nil)
	store.seedGoalSet(channel, 1, []Goal{bitsGoal, rollingGoal}, nil, nil, nil)
	store.canonicalBits[channel] = time.UnixMilli(now - 5000).UTC().Format(time.RFC3339Nano)
	client, _, _, _ := newGoalTestClient(store, now)
	ctx := context.Background()
	expires := time.UnixMilli(now + 1000).UTC()
	occurred := time.UnixMilli(now - 1000).UTC()
	journaled := time.UnixMilli(now - 1000).UTC()

	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "legacy", "channel.bits.received", "channel.cheer",
		occurred, journaled, expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != 0 {
		t.Fatalf("legacy bits with canonical config must be skipped: %#v", store.contributions)
	}
	store.canonicalBits[channel] = time.UnixMilli(now + 5000).UTC().Format(time.RFC3339Nano)
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "legacy-later", "channel.bits.received", "channel.cheer",
		occurred, journaled, expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != 1 {
		t.Fatalf("legacy bits created before canonical config should count: %#v", store.contributions)
	}
	store.canonicalBits[channel] = "not-a-date"
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "legacy-invalid", "channel.bits.received", "channel.cheer",
		occurred, journaled, expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != 1 {
		t.Fatal("invalid canonical created_at must suppress legacy bits")
	}
	store.failOn("FindCanonicalBitsCreatedAt", errors.New("canonical unavailable"))
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "legacy-error", "channel.bits.received", "channel.cheer",
		occurred, journaled, expires, map[string]any{"bits": float64(5)}); err == nil || !strings.Contains(err.Error(), "canonical unavailable") {
		t.Fatalf("canonical lookup error = %v", err)
	}
	delete(store.fail, "FindCanonicalBitsCreatedAt")

	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "follow", "channel.follow.received", "channel.follow",
		occurred, journaled, expires, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	var rollingContribution *Contribution
	for _, contribution := range store.contributions {
		if contribution.Goal == "roll" {
			copied := contribution
			rollingContribution = &copied
		}
	}
	if rollingContribution == nil || rollingContribution.ExpiresAt == nil ||
		rollingContribution.ExpiresAt.UnixMilli() != occurred.UnixMilli()+60_000 {
		t.Fatalf("rolling contribution = %#v", rollingContribution)
	}
	beforeZero := len(store.contributions)
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", zeroChannel, "zero-bits", "channel.bits.received", "channel.bits.use",
		occurred, journaled, expires, map[string]any{"bits": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != beforeZero {
		t.Fatal("zero-value currency conversion must not insert a contribution")
	}

	// Provider errors propagate from the relevant store calls.
	store.failOn("FindGoalSet", errors.New("state unavailable"))
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "err", "channel.follow.received", "channel.follow",
		occurred, journaled, expires, map[string]any{}); err == nil || !strings.Contains(err.Error(), "state unavailable") {
		t.Fatalf("state error = %v", err)
	}
	delete(store.fail, "FindGoalSet")
	store.failOn("UpsertContribution", errors.New("write unavailable"))
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "err-write", "channel.follow.received", "channel.follow",
		occurred, journaled, expires, map[string]any{}); err == nil || !strings.Contains(err.Error(), "write unavailable") {
		t.Fatalf("write error = %v", err)
	}
	delete(store.fail, "UpsertContribution")
	// A concurrent duplicate contribution is accepted after readback compares fields.
	store.concurrentContributionInsert = true
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "race", "channel.follow.received", "channel.follow",
		occurred, journaled, expires, map[string]any{}); err != nil {
		t.Fatalf("concurrent contribution error: %v", err)
	}
	store.concurrentContributionInsert = true
	store.failOn("FindContribution", errors.New("readback unavailable"))
	if err := client.ApplyChannelGoalEvent(ctx, "twitch-eventsub", channel, "race2", "channel.follow.received", "channel.follow",
		occurred, journaled, expires, map[string]any{}); err == nil || !strings.Contains(err.Error(), "readback unavailable") {
		t.Fatalf("readback error = %v", err)
	}
}

func TestApplyCustomGoalEventAndReceiptFence(t *testing.T) {
	now := testNowMs()
	channel := "channel"
	store := newFakeStore()
	store.users[channel] = "pro"
	goal := currencyGoalForTest("g", now-10_000, 25_000)
	store.seedGoalSet(channel, 1, []Goal{goal}, nil, nil, nil)
	client, _, publisher, _ := newGoalTestClient(store, now)
	ctx := context.Background()
	expires := time.UnixMilli(now + 3_600_000).UTC()
	occurred := time.UnixMilli(now - 2000).UTC()
	journaled := time.UnixMilli(now - 1500).UTC()
	payload := bson.M{"itemKey": "streamloots_chest", "quantity": float64(1)}
	eventKey := "sale:😀"

	apply := func(key string, payload bson.M, at, journaledAt time.Time) error {
		return client.ApplyCustomGoalEvent(ctx, "goals-custom", "goal.item.added", "domain", channel, key,
			at, journaledAt, expires, payload)
	}
	if err := apply(eventKey, payload, occurred, journaled); err != nil {
		t.Fatal(err)
	}
	if err := apply(eventKey, payload, occurred, journaled); err != nil {
		t.Fatalf("replay error: %v", err)
	}
	if len(store.contributions) != 1 {
		t.Fatalf("contributions = %d, want 1", len(store.contributions))
	}
	if len(store.customReceipts) != 1 {
		t.Fatalf("receipts = %d, want 1", len(store.customReceipts))
	}
	for _, receipt := range store.customReceipts {
		if !receipt.TimestampsValid || receipt.Quantity != 1 {
			t.Fatalf("receipt = %#v", receipt)
		}
	}
	if len(publisher.calls) != 2 {
		t.Fatalf("publisher calls = %d, want 2", len(publisher.calls))
	}
	// Same event key with a different fingerprint is a conflict and leaves state untouched.
	if err := apply(eventKey, bson.M{"itemKey": "streamloots_chest", "quantity": float64(2)}, occurred, journaled); err == nil {
		t.Fatal("different quantity must conflict")
	} else {
		requireGoalErrorCode(t, err, "conflict")
	}
	if err := apply(eventKey, bson.M{"itemKey": "other_item", "quantity": float64(1)}, occurred, journaled); err == nil {
		t.Fatal("different item must conflict")
	} else {
		requireGoalErrorCode(t, err, "conflict")
	}
	if len(store.contributions) != 1 || len(store.customReceipts) != 1 {
		t.Fatal("conflict changed persisted state")
	}
	// A new event key accumulates, even when not configured on the goal? unknown item skips.
	if err := apply("sale2", bson.M{"itemKey": "other_item", "quantity": float64(1)}, occurred, journaled); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != 1 {
		t.Fatal("unknown item inserted a contribution")
	}
	if err := apply("sale3", payload, occurred, journaled); err != nil {
		t.Fatal(err)
	}
	if len(store.contributions) != 2 {
		t.Fatalf("contributions after sale3 = %d, want 2", len(store.contributions))
	}

	// First-occurrence receipt time wins on replay and cannot backfill goals created later.
	firstAt := time.UnixMilli(now - 5000).UTC()
	firstJournaled := time.UnixMilli(now - 4000).UTC()
	if err := apply("first-occurrence", payload, firstAt, firstJournaled); err != nil {
		t.Fatal(err)
	}
	laterCreated := now - 3000
	laterGoal := currencyGoalForTest("later", laterCreated, 25_000)
	laterGoal.StartsAt = laterCreated
	store.seedGoalSet(channel, 1, []Goal{goal, laterGoal}, nil, nil, nil)
	if err := apply("first-occurrence", payload, occurred, journaled); err != nil {
		t.Fatal(err)
	}
	beforeLater := 0
	afterLater := 0
	for _, contribution := range store.contributions {
		if contribution.Goal == "later" {
			if contribution.OccurredAt == firstAt.UnixMilli() {
				beforeLater++
			} else {
				afterLater++
			}
		}
	}
	if beforeLater != 0 || afterLater != 0 {
		t.Fatalf("old receipt backfilled newly created goal: %d %d", beforeLater, afterLater)
	}

	// Concurrent identical first inserts are accepted after duplicate-key readback.
	freshStore := newFakeStore()
	freshStore.users[channel] = "pro"
	freshStore.seedGoalSet(channel, 1, []Goal{goal}, nil, nil, nil)
	freshStore.concurrentCustomInsert = true
	freshStore.concurrentContributionInsert = true
	freshClient, _, _, _ := newGoalTestClient(freshStore, now)
	if err := freshClient.ApplyCustomGoalEvent(ctx, "goals-custom", "goal.item.added", "domain", channel, "concurrent",
		occurred, journaled, expires, payload); err != nil {
		t.Fatalf("concurrent custom apply error: %v", err)
	}
	if len(freshStore.contributions) != 1 || len(freshStore.customReceipts) != 1 {
		t.Fatalf("concurrent state = %d contributions %d receipts", len(freshStore.contributions), len(freshStore.customReceipts))
	}

	// Validation and guards.
	if err := client.ApplyCustomGoalEvent(ctx, "goals-custom", "goal.item.added", "domain", channel, "",
		occurred, journaled, expires, payload); err == nil {
		t.Fatal("missing event key must fail")
	} else {
		requireGoalErrorCode(t, err, "invalid")
	}
	if err := apply("bad-item", bson.M{"itemKey": "Bad-Key", "quantity": float64(1)}, occurred, journaled); err == nil {
		t.Fatal("invalid item key must fail")
	}
	if err := apply("bad-qty", bson.M{"itemKey": "streamloots_chest", "quantity": float64(0)}, occurred, journaled); err == nil {
		t.Fatal("invalid quantity must fail")
	}
	if err := apply("expired", payload, occurred, journaled); err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyCustomGoalEvent(ctx, "goals-custom", "goal.item.added", "domain", channel, "expired",
		occurred, journaled, time.UnixMilli(now-1).UTC(), payload); err != nil {
		t.Fatalf("expired custom event error: %v", err)
	}
	for _, call := range []struct {
		source, eventType, topic, channel string
	}{
		{"twitch-eventsub", "goal.item.added", "domain", channel},
		{"goals-custom", "goal.item.added", "channel", channel},
		{"goals-custom", "goal.item.added", "domain", ""},
	} {
		if err := client.ApplyCustomGoalEvent(ctx, call.source, call.eventType, call.topic, call.channel, "ignored-guard",
			occurred, journaled, expires, payload); err != nil {
			t.Fatalf("guard case %#v error: %v", call, err)
		}
	}

	// Invalid stored timestamps error.
	badStore := newFakeStore()
	badStore.users[channel] = "pro"
	badStore.seedGoalSet(channel, 1, []Goal{goal}, nil, nil, nil)
	badStore.customReceipts[customReceiptID(channel, "bad-times")] = CustomReceipt{
		Channel:     channel,
		Fingerprint: customFingerprint("streamloots_chest", 1),
		ItemKey:     "streamloots_chest",
		Quantity:    1,
	}
	badClient, _, _, _ := newGoalTestClient(badStore, now)
	if err := badClient.ApplyCustomGoalEvent(ctx, "goals-custom", "goal.item.added", "domain", channel, "bad-times",
		occurred, journaled, expires, payload); err == nil || err.Error() != "Custom goal receipt has invalid timestamps" {
		t.Fatalf("invalid timestamps error = %v", err)
	}

	// Provider errors propagate.
	errStore := newFakeStore()
	errStore.users[channel] = "pro"
	errStore.seedGoalSet(channel, 1, []Goal{goal}, nil, nil, nil)
	errClient, _, _, _ := newGoalTestClient(errStore, now)
	errStore.failOn("UpsertCustomReceipt", errors.New("receipt unavailable"))
	if err := errClient.ApplyCustomGoalEvent(ctx, "goals-custom", "goal.item.added", "domain", channel, "err",
		occurred, journaled, expires, payload); err == nil || !strings.Contains(err.Error(), "receipt unavailable") {
		t.Fatalf("upsert receipt error = %v", err)
	}
	delete(errStore.fail, "UpsertCustomReceipt")
	errStore.failOn("FindGoalSet", errors.New("goals unavailable"))
	if err := errClient.ApplyCustomGoalEvent(ctx, "goals-custom", "goal.item.added", "domain", channel, "err2",
		occurred, journaled, expires, payload); err == nil || !strings.Contains(err.Error(), "goals unavailable") {
		t.Fatalf("find goal set error = %v", err)
	}
}

func TestAssertCustomGoalReceiptCompatible(t *testing.T) {
	now := testNowMs()
	channel := "channel"
	store := newFakeStore()
	store.users[channel] = "pro"
	client, _, _, _ := newGoalTestClient(store, now)
	ctx := context.Background()
	if err := client.AssertCustomGoalReceiptCompatible(ctx, channel, "event-1", "streamloots_chest", 1); err != nil {
		t.Fatalf("fresh receipt error: %v", err)
	}
	id := customReceiptID(channel, "event-1")
	fingerprint := customFingerprint("streamloots_chest", 1)
	store.customReceipts[id] = CustomReceipt{ID: id, Channel: channel, Fingerprint: fingerprint, ItemKey: "streamloots_chest", Quantity: 1}
	if err := client.AssertCustomGoalReceiptCompatible(ctx, channel, "event-1", "streamloots_chest", 1); err != nil {
		t.Fatalf("same fingerprint error: %v", err)
	}
	if err := client.AssertCustomGoalReceiptCompatible(ctx, channel, "event-1", "other_item", 1); err == nil {
		t.Fatal("different item must conflict")
	} else {
		requireGoalErrorCode(t, err, "conflict")
		var goalErr *GoalError
		errors.As(err, &goalErr)
		if goalErr.Status != 409 {
			t.Fatalf("conflict status = %d", goalErr.Status)
		}
	}
	if err := client.AssertCustomGoalReceiptCompatible(ctx, channel, "event-1", "streamloots_chest", 2); err == nil {
		t.Fatal("different quantity must conflict")
	}
	if err := client.AssertCustomGoalReceiptCompatible(ctx, "", "event-1", "streamloots_chest", 1); err == nil {
		t.Fatal("missing channel must fail")
	}
	if err := client.AssertCustomGoalReceiptCompatible(ctx, channel, "event-1", "bad key", 1); err == nil {
		t.Fatal("invalid item key must fail")
	}
	if err := client.AssertCustomGoalReceiptCompatible(ctx, channel, "event-1", "streamloots_chest", 0); err == nil {
		t.Fatal("invalid quantity must fail")
	}
	store.failOn("FindCustomReceipt", errors.New("admission unavailable"))
	if err := client.AssertCustomGoalReceiptCompatible(ctx, channel, "event-2", "streamloots_chest", 1); err == nil || !strings.Contains(err.Error(), "admission unavailable") {
		t.Fatalf("admission error = %v", err)
	}
}

func TestGoalSnapshotProjectionAndProviderErrors(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	store := newFakeStore()
	client, _, _, _ := newGoalTestClient(store, now)

	if _, err := client.GoalPlan(ctx, "missing"); err == nil {
		t.Fatal("missing user must fail plan lookup")
	} else {
		requireGoalErrorCode(t, err, "not_found")
	}
	store.failOn("FindUserPlan", errors.New("users unavailable"))
	if _, err := client.GoalSnapshot(ctx, "missing", now); err == nil || !strings.Contains(err.Error(), "users unavailable") {
		t.Fatalf("user lookup error = %v", err)
	}
	delete(store.fail, "FindUserPlan")

	channel := "channel"
	store.users[channel] = "premium"
	store.follows[channel] = 2
	store.subs[channel] = 3
	followGoal := Goal{ID: "f", Name: "Current follows", Metric: GoalMetricFollows, Mode: GoalModeCurrent, Target: 5,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{}}
	subGoal := Goal{ID: "s", Name: "Current subs", Metric: GoalMetricSubs, Mode: GoalModeCurrent, Target: 3,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{}}
	scheduledGoal := Goal{ID: "scheduled", Name: "Scheduled", Metric: GoalMetricFollows, Mode: GoalModeTotal, Target: 10,
		CreatedAt: now, StartsAt: now + 1000, Actions: &GoalActions{}}
	totalGoal := Goal{ID: "total", Name: "Total", Metric: GoalMetricFollows, Mode: GoalModeTotal, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, Actions: &GoalActions{}}
	endedGoal := Goal{ID: "ended", Name: "Ended", Metric: GoalMetricFollows, Mode: GoalModeFixed, Target: 10,
		CreatedAt: now - 10_000, StartsAt: now - 10_000, EndsAt: func() *int64 { v := now - 500; return &v }(), Actions: &GoalActions{}}
	rules := []TwitchGoalRule{{
		Type:       "follow",
		Completion: &TwitchGoalAction{GoalAction: GoalAction{Type: GoalActionMessage, Text: "We did it!"}, ArmedAt: now - 1000},
	}}
	store.seedGoalSet(channel, 7, []Goal{followGoal, subGoal, scheduledGoal, totalGoal, endedGoal}, nil, nil, rules)
	store.twitchStates[channel+":twitchgoals"] = LiveStateDocument{
		ID: channel + ":twitchgoals", Revision: 2,
		State: &StoredTwitchGoals{
			Goals: []TwitchGoal{{
				ID: "tg", Type: "follow", Description: "Road", Current: 420, Target: 500,
				StartedAt: twitchISO(-3_600_000), Phase: TwitchGoalPhaseActive,
			}},
			Receipts: []string{}, Access: "ok",
		},
	}
	twitchOutcomes := store.goalSets[channel]["outcomes"].(bson.M)
	twitchOutcomes["twitch:tg"] = encodeGoalOutcome(GoalOutcome{
		Phase: GoalPhaseCompleted, Sequence: 1, At: now - 310_000, ActionStatus: GoalActionRunning,
	})
	snapshot, err := client.GoalSnapshot(ctx, channel, now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Plan != GoalPlanPremium || snapshot.Limit != 3 || len(snapshot.Metrics) != 4 || snapshot.Revision != 7 || snapshot.ServerTime != now {
		t.Fatalf("snapshot metadata = %#v", snapshot)
	}
	if len(snapshot.Goals) != 5 {
		t.Fatalf("goals = %d", len(snapshot.Goals))
	}
	if snapshot.Goals[0].Current != 2 || snapshot.Goals[0].Percent != 40 || snapshot.Goals[0].Status != "active" {
		t.Fatalf("current follows goal = %#v", snapshot.Goals[0])
	}
	if snapshot.Goals[1].Current != 3 || snapshot.Goals[1].Percent != 100 || snapshot.Goals[1].Status != "reached" {
		t.Fatalf("current subs goal = %#v", snapshot.Goals[1])
	}
	if snapshot.Goals[2].Status != "scheduled" || snapshot.Goals[4].Status != "ended" {
		t.Fatalf("statuses = %q %q", snapshot.Goals[2].Status, snapshot.Goals[4].Status)
	}
	if snapshot.Twitch.Access != "ok" || len(snapshot.Twitch.Goals) != 1 ||
		snapshot.Twitch.Goals[0].Outcome == nil || snapshot.Twitch.Goals[0].Outcome.ActionStatus != GoalActionUnknown {
		t.Fatalf("twitch snapshot = %#v", snapshot.Twitch)
	}
	if len(snapshot.Twitch.Rules) != 1 || snapshot.Twitch.Rules[0].Completion == nil || snapshot.Twitch.Rules[0].Completion.Text != "We did it!" {
		t.Fatalf("twitch rules = %#v", snapshot.Twitch.Rules)
	}
	foundNewBit := false
	for _, typ := range snapshot.Twitch.ActionTypes {
		if typ == "new_bit" {
			foundNewBit = true
		}
	}
	if !foundNewBit {
		t.Fatal("premium actionTypes must include new_bit")
	}

	// Counts are queried only for needed metrics.
	followOnlyChannel := "follow-only"
	store.users[followOnlyChannel] = "free"
	store.follows[followOnlyChannel] = 1
	store.seedGoalSet(followOnlyChannel, 1, []Goal{Goal{
		ID: "f", Name: "F", Metric: GoalMetricFollows, Mode: GoalModeCurrent, Target: 2,
		CreatedAt: now - 1000, StartsAt: now - 1000, Actions: &GoalActions{},
	}}, nil, nil, nil)
	store.failOn("CountActiveSubscriptions", errors.New("subs must not be queried"))
	if _, err := client.GoalSnapshot(ctx, followOnlyChannel, now); err != nil {
		t.Fatalf("follows-only snapshot queried subscriptions: %v", err)
	}
	delete(store.fail, "CountActiveSubscriptions")
	store.failOn("CountActiveFollows", errors.New("follows unavailable"))
	if _, err := client.GoalSnapshot(ctx, followOnlyChannel, now); err == nil || !strings.Contains(err.Error(), "follows unavailable") {
		t.Fatalf("count follows error = %v", err)
	}
	delete(store.fail, "CountActiveFollows")

	// A failed Twitch goals read never hides the channel's own goals.
	store.failOn("ReadTwitchState", errors.New("twitch state unavailable"))
	snapshot, err = client.GoalSnapshot(ctx, channel, now)
	if err != nil {
		t.Fatalf("twitch read failure must be swallowed: %v", err)
	}
	if snapshot.Twitch.Access != "unknown" || len(snapshot.Twitch.Goals) != 0 || len(snapshot.Goals) != 5 {
		t.Fatalf("twitch failure snapshot = %#v", snapshot)
	}
	delete(store.fail, "ReadTwitchState")

	// Monthly period/outcome projection and stale running -> unknown.
	monthlyChannel := "monthly"
	store.users[monthlyChannel] = "pro"
	feb := time.Date(2026, 2, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
	monthly := currencyGoalForTest("m", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli(), 100)
	monthly.Mode = GoalModeMonthly
	monthly.TimeZone = "UTC"
	store.seedGoalSet(monthlyChannel, 1, []Goal{monthly}, map[string]GoalOutcome{
		"m:2026-02": {Phase: GoalPhaseCompleted, Sequence: 1, At: feb - 310_000, ActionStatus: GoalActionRunning},
	}, map[string]string{"m": "2026-01"}, nil)
	snapshot, err = client.GoalSnapshot(ctx, monthlyChannel, feb)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Goals[0].Period == nil || snapshot.Goals[0].Period.Key != "2026-02" ||
		snapshot.Goals[0].Outcome == nil || snapshot.Goals[0].Outcome.ActionStatus != GoalActionUnknown {
		t.Fatalf("monthly snapshot = %#v", snapshot.Goals[0])
	}

	// Invalid aggregate totals propagate GoalError.
	badTotalChannel := "bad-total"
	store.users[badTotalChannel] = "free"
	store.seedGoalSet(badTotalChannel, 1, []Goal{{
		ID: "t", Name: "T", Metric: GoalMetricFollows, Mode: GoalModeTotal, Target: 10,
		CreatedAt: now - 1000, StartsAt: now - 1000, Actions: &GoalActions{},
	}}, nil, nil, nil)
	store.addContribution("negative", Contribution{Channel: badTotalChannel, Goal: "t", OccurredAt: now - 100, Amount: -1})
	if _, err := client.GoalSnapshot(ctx, badTotalChannel, now); err == nil {
		t.Fatal("negative aggregate must fail")
	} else {
		requireGoalErrorCode(t, err, "invalid")
	}
	store.contributions["negative"] = Contribution{Channel: badTotalChannel, Goal: "t", OccurredAt: now - 100, Amount: maxSafeInteger + 1}
	if _, err := client.GoalSnapshot(ctx, badTotalChannel, now); err == nil {
		t.Fatal("overflowing aggregate must fail")
	}
}

func TestChangeGoalAndTwitchRules(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	store := newFakeStore()
	channel := "channel"
	store.users[channel] = "free"
	store.follows[channel] = 3
	store.subs[channel] = 1
	client, _, _, _ := newGoalTestClient(store, now)
	createInput := func(name, mode string, extra map[string]any) map[string]any {
		input := map[string]any{"name": name, "metric": "follows", "mode": mode, "target": float64(10)}
		for key, value := range extra {
			input[key] = value
		}
		return input
	}
	state, err := client.ChangeGoal(ctx, channel, "create", createInput("first", "total", nil), 0, "")
	if err != nil || state.Revision != 1 || len(state.Goals) != 1 || state.ID == "" {
		t.Fatalf("create first = %#v err=%v", state, err)
	}
	firstID := state.ID
	if state.Goals[0].CreatedAt != now || state.Goals[0].StartsAt != now || state.Goals[0].Actions == nil {
		t.Fatalf("created goal fields = %#v", state.Goals[0])
	}
	monthlyInput := map[string]any{
		"name": "monthly", "metric": "currency", "mode": "monthly", "target": float64(100),
		"timeZone": "UTC", "currency": map[string]any{
			"code": "USD", "bitValue": float64(1), "subscriptionValue": float64(1), "items": []any{},
		},
	}
	store.users[channel] = "pro"
	state, err = client.ChangeGoal(ctx, channel, "create", createInput("second", "total", nil), 1, "")
	if err != nil || state.Revision != 2 {
		t.Fatalf("create second = %#v err=%v", state, err)
	}
	state, err = client.ChangeGoal(ctx, channel, "create", monthlyInput, 2, "")
	if err != nil || state.Revision != 3 || len(state.Goals) != 3 {
		t.Fatalf("create monthly = %#v err=%v", state, err)
	}
	monthlyID := state.ID
	if cursors := store.goalSets[channel]["monthlyCursors"].(bson.M); cursors[monthlyID] != "2026-11" {
		t.Fatalf("monthly cursor = %#v", cursors)
	}
	state, err = client.ChangeGoal(ctx, channel, "create", createInput("fourth", "total", nil), 3, "")
	if err != nil || state.Revision != 4 {
		t.Fatalf("create fourth = %#v err=%v", state, err)
	}
	if _, err := client.ChangeGoal(ctx, channel, "create", createInput("limit", "total", nil), 4, ""); err == nil {
		t.Fatal("pro plan limit 4 must be enforced")
	} else {
		requireGoalErrorCode(t, err, "limit")
	}
	// Stale revision fails before any edit.
	if _, err := client.ChangeGoal(ctx, channel, "edit", map[string]any{"name": "x", "target": float64(11)}, 2, firstID); err == nil {
		t.Fatal("stale revision must conflict")
	} else {
		requireGoalErrorCode(t, err, "conflict")
	}
	// Edit only allows name, target, actions.
	if _, err := client.ChangeGoal(ctx, channel, "edit", map[string]any{"name": "x", "target": float64(11), "metric": "subs"}, 4, firstID); err == nil {
		t.Fatal("editing metric must be rejected")
	}
	state, err = client.ChangeGoal(ctx, channel, "edit", map[string]any{
		"name": "  edited  ", "target": float64(20),
		"actions": map[string]any{"completion": map[string]any{"type": "message", "text": " done "}},
	}, 4, firstID)
	if err != nil || state.Revision != 5 || state.Goals[0].Name != "edited" || state.Goals[0].Target != 20 ||
		state.Goals[0].Actions.Completion == nil || state.Goals[0].Actions.Completion.Text != "done" {
		t.Fatalf("edit = %#v err=%v", state, err)
	}
	if _, err := client.ChangeGoal(ctx, channel, "edit", map[string]any{"name": "x", "target": float64(2)}, 5, "missing"); err == nil {
		t.Fatal("editing missing goal must fail")
	} else {
		requireGoalErrorCode(t, err, "not_found")
	}
	// Downgrade preserves goals but blocks new ones.
	store.users[channel] = "free"
	state, err = client.ChangeGoal(ctx, channel, "create", createInput("blocked", "total", nil), 5, "")
	if err == nil {
		t.Fatal("free limit 2 must block create with 4 existing goals")
	} else {
		requireGoalErrorCode(t, err, "limit")
	}
	if _, err := client.GoalPlan(ctx, channel); err != nil {
		t.Fatalf("plan after downgrade error: %v", err)
	}
	// Delete removes contributions and outcome keys for the goal.
	store.addContribution("c1", Contribution{Channel: channel, Goal: firstID, OccurredAt: now - 100, Amount: 5})
	store.addContribution("c2", Contribution{Channel: channel, Goal: "other", OccurredAt: now - 100, Amount: 5})
	rawOutcomes := store.goalSets[channel]["outcomes"].(bson.M)
	rawOutcomes[firstID] = encodeGoalOutcome(GoalOutcome{Phase: GoalPhaseCompleted, Sequence: 1, At: now, ActionStatus: GoalActionFinished})
	rawOutcomes[firstID+":2026-10"] = encodeGoalOutcome(GoalOutcome{Phase: GoalPhaseCompleted, Sequence: 1, At: now, ActionStatus: GoalActionFinished})
	rawOutcomes["other:2026-10"] = encodeGoalOutcome(GoalOutcome{Phase: GoalPhaseFailed, Sequence: 1, At: now, ActionStatus: GoalActionFinished})
	state, err = client.ChangeGoal(ctx, channel, "delete", map[string]any{}, 5, firstID)
	if err != nil || state.Revision != 6 || len(state.Goals) != 3 || state.ID != firstID {
		t.Fatalf("delete = %#v err=%v", state, err)
	}
	if _, ok := store.contributions["c1"]; ok {
		t.Fatal("deleted goal contributions remain")
	}
	if _, ok := store.contributions["c2"]; !ok {
		t.Fatal("unrelated contributions deleted")
	}
	if _, ok := rawOutcomes[firstID]; ok {
		t.Fatal("deleted goal outcome remains")
	}
	if _, ok := rawOutcomes[firstID+":2026-10"]; ok {
		t.Fatal("deleted monthly outcome remains")
	}
	if _, ok := rawOutcomes["other:2026-10"]; !ok {
		t.Fatal("unrelated outcome deleted")
	}

	// Twitch goal rules create rules-only documents and preserve armedAt.
	rulesChannel := "rules"
	store.users[rulesChannel] = "free"
	actions := map[string]any{"actions": map[string]any{
		"completion": map[string]any{"type": "message", "text": "A"},
		"failure":    map[string]any{"type": "ast", "text": "$(user)"},
	}}
	if err := client.ChangeTwitchGoalRule(ctx, rulesChannel, "donation", actions, 0); err == nil {
		t.Fatal("unknown Twitch goal type must fail")
	} else {
		requireGoalErrorCode(t, err, "invalid")
	}
	if err := client.ChangeTwitchGoalRule(ctx, rulesChannel, "follow", actions, 0); err != nil {
		t.Fatal(err)
	}
	if doc := store.goalSets[rulesChannel]; doc == nil || doc["revision"] != float64(1) || doc["twitchActions"] == nil {
		t.Fatalf("rules doc = %#v", doc)
	}
	var storedRule TwitchGoalRule
	for _, rawRule := range docArray(store.goalSets[rulesChannel]["twitchActions"]) {
		raw := docMap(rawRule)
		if raw["type"] == "follow" {
			storedRule = decodeTwitchGoalRule(raw)
		}
	}
	if storedRule.Completion == nil || storedRule.Completion.ArmedAt != now || storedRule.Failure == nil || storedRule.Failure.ArmedAt != now {
		t.Fatalf("stored rule = %#v", storedRule)
	}
	// Unchanged action preserves its armedAt while failure changes.
	client.clock = fixedGoalClock{now: time.UnixMilli(now + 5000).UTC()}
	change := map[string]any{"actions": map[string]any{
		"completion": map[string]any{"type": "message", "text": "A"},
		"failure":    map[string]any{"type": "message", "text": "B"},
	}}
	if err := client.ChangeTwitchGoalRule(ctx, rulesChannel, "follow", change, 1); err != nil {
		t.Fatal(err)
	}
	for _, rawRule := range docArray(store.goalSets[rulesChannel]["twitchActions"]) {
		raw := docMap(rawRule)
		if raw["type"] == "follow" {
			storedRule = decodeTwitchGoalRule(raw)
		}
	}
	if storedRule.Completion.ArmedAt != now || storedRule.Failure.ArmedAt != now+5000 {
		t.Fatalf("armedAt = %#v", storedRule)
	}
	if err := client.ChangeTwitchGoalRule(ctx, rulesChannel, "new_bit", map[string]any{"actions": map[string]any{
		"completion": map[string]any{"type": "message", "text": "Bits!"},
	}}, 2); err == nil {
		t.Fatal("free plan must reject new_bit actions")
	} else {
		requireGoalErrorCode(t, err, "plan_required")
	}
	store.users[rulesChannel] = "pro"
	if err := client.ChangeTwitchGoalRule(ctx, rulesChannel, "new_bit", map[string]any{"actions": map[string]any{
		"completion": map[string]any{"type": "message", "text": "Bits!"},
	}}, 2); err != nil {
		t.Fatalf("pro plan new_bit rule error: %v", err)
	}
	if err := client.ChangeTwitchGoalRule(ctx, rulesChannel, "new_bit", map[string]any{"actions": map[string]any{}}, 3); err != nil {
		t.Fatal(err)
	}
	for _, rawRule := range docArray(store.goalSets[rulesChannel]["twitchActions"]) {
		if decodeTwitchGoalRule(docMap(rawRule)).Type == "new_bit" {
			t.Fatal("removed rule still present")
		}
	}
	if err := client.ChangeTwitchGoalRule(ctx, rulesChannel, "follow", change, 1); err == nil {
		t.Fatal("stale rule revision must conflict")
	} else {
		requireGoalErrorCode(t, err, "conflict")
	}
}
