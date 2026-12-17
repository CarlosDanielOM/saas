package interactions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/domain"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestClientApplyPollAndPredictionPersistence(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	store := newFakeStore()
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	channel := "canal-ñ😀"

	begin := domain.OverlayInteractionEvent{
		ChannelID:        channel,
		SourceEventID:    "receipt-ñ-1",
		SubscriptionType: "channel.poll.begin",
		Timestamp:        "2026-12-17T10:00:01.000Z",
		Event:            pollRaw(0, 0),
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), begin); err != nil {
		t.Fatalf("begin error: %v", err)
	}
	row := store.row(channel + ":poll")
	if row == nil || row.revision != 1 {
		t.Fatalf("begin row = %#v", row)
	}
	beginState := decodeInteractionState(row.state)
	if beginState == nil || beginState.Revision != 1 || beginState.Choices[0].Votes != 0 {
		t.Fatalf("begin state = %#v", beginState)
	}
	if strings.Contains(encodedJSON(row.state), "top_predictors") {
		t.Fatalf("unexpected private field in poll state")
	}

	progressRaw := pollRaw(20, 10)
	progressRaw["choices"].([]any)[0].(map[string]any)["channel_points_votes"] = int64(12)
	progress := domain.OverlayInteractionEvent{
		ChannelID:        channel,
		SourceEventID:    "receipt-ñ-2",
		SubscriptionType: "channel.poll.progress",
		Timestamp:        "2026-12-17T10:00:30.000Z",
		Event:            progressRaw,
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), progress); err != nil {
		t.Fatalf("progress error: %v", err)
	}
	row = store.row(channel + ":poll")
	state := decodeInteractionState(row.state)
	if row.revision != 2 || state.Revision != 2 || state.Choices[0].Votes != 20 || *state.Choices[0].ChannelPointsVotes != 12 {
		t.Fatalf("progress row=%#v state=%#v", row, state)
	}
	updatesAfterProgress := store.updates
	if err := client.ApplyOverlayInteractionEvent(context.Background(), progress); err != nil {
		t.Fatalf("duplicate progress error: %v", err)
	}
	if store.updates != updatesAfterProgress || store.row(channel+":poll").revision != 2 {
		t.Fatalf("duplicate receipt wrote state")
	}
	older := progress
	older.SourceEventID = "receipt-old"
	older.Timestamp = "2026-12-17T10:00:20.000Z"
	older.Event = pollRaw(999, 1)
	if err := client.ApplyOverlayInteractionEvent(context.Background(), older); err != nil {
		t.Fatalf("older progress error: %v", err)
	}
	if store.row(channel+":poll").revision != 2 {
		t.Fatalf("older snapshot changed state")
	}

	newerRaw := pollRaw(1, 1)
	newerRaw["id"] = "poll-2"
	newerRaw["started_at"] = "2026-12-17T10:05:00Z"
	newer := domain.OverlayInteractionEvent{
		ChannelID:        channel,
		SourceEventID:    "receipt-ñ-3",
		SubscriptionType: "channel.poll.begin",
		Timestamp:        "2026-12-17T10:05:01.000Z",
		Event:            newerRaw,
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), newer); err != nil {
		t.Fatalf("newer poll error: %v", err)
	}
	row = store.row(channel + ":poll")
	if row.revision != 3 || decodeInteractionState(row.state).ID != "poll-2" {
		t.Fatalf("newer poll row = %#v", row)
	}

	// Predictions retain only public outcome aggregates (no top_predictors).
	predChannel := "pred-ñ😀"
	predRaw := predictionRaw(3, 400)
	if err := client.ApplyOverlayInteractionEvent(context.Background(), domain.OverlayInteractionEvent{
		ChannelID:        predChannel,
		SourceEventID:    "pred-receipt-1",
		SubscriptionType: "channel.prediction.progress",
		Timestamp:        "2026-12-17T10:00:10.000Z",
		Event:            predRaw,
	}); err != nil {
		t.Fatalf("prediction progress error: %v", err)
	}
	predRow := store.row(predChannel + ":prediction")
	if predRow == nil || predRow.revision != 1 {
		t.Fatalf("prediction row = %#v", predRow)
	}
	predEncoded := encodedJSON(predRow.state)
	if strings.Contains(predEncoded, "private-user") || strings.Contains(predEncoded, "top_predictors") {
		t.Fatalf("prediction persistence leaked private predictors: %s", predEncoded)
	}
	if strings.Contains(predEncoded, `"channelPointsVotes"`) {
		t.Fatalf("prediction choices must omit channelPointsVotes: %s", predEncoded)
	}
}

func TestClientApplyHypeTrainAndAdBreakPersistence(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC))
	store := newFakeStore()
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	channel := "hype-ñ😀"

	begin := domain.OverlayInteractionEvent{
		ChannelID:        channel,
		SourceEventID:    "h1",
		SubscriptionType: "channel.hype_train.begin",
		Timestamp:        liveTime(1000),
		Event:            hypeBeginRaw(map[string]any{"id": "train-1", "total": int64(137), "level": int64(1)}),
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), begin); err != nil {
		t.Fatalf("hype begin error: %v", err)
	}
	row := store.row(channel + ":hypetrain")
	if row == nil || row.revision != 1 {
		t.Fatalf("hype row = %#v", row)
	}
	train := decodeStoredHypeTrain(row.state)
	if train == nil || train.Train == nil || train.Train.ID != "train-1" || train.Train.Phase != "active" {
		t.Fatalf("hype state = %#v", train)
	}
	if strings.Contains(encodedJSON(row.state), "private-requester") {
		t.Fatalf("hype state leaked requester")
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), begin); err != nil {
		t.Fatalf("hype duplicate error: %v", err)
	}
	if store.row(channel+":hypetrain").revision != 1 {
		t.Fatalf("hype duplicate wrote state")
	}
	progress := domain.OverlayInteractionEvent{
		ChannelID:        channel,
		SourceEventID:    "h2",
		SubscriptionType: "channel.hype_train.progress",
		Timestamp:        liveTime(2000),
		Event:            hypeBeginRaw(map[string]any{"id": "train-1", "total": int64(300), "progress": int64(300), "level": int64(1)}),
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), progress); err != nil {
		t.Fatalf("hype progress error: %v", err)
	}
	row = store.row(channel + ":hypetrain")
	train = decodeStoredHypeTrain(row.state)
	if row.revision != 2 || train.Train.Total != 300 || train.Train.AllTimeHigh == nil {
		t.Fatalf("hype progress row=%#v train=%#v", row, train)
	}
	end := domain.OverlayInteractionEvent{
		ChannelID:        channel,
		SourceEventID:    "h3",
		SubscriptionType: "channel.hype_train.end",
		Timestamp:        liveTime(4000),
		Event:            hypeEndRaw(map[string]any{"id": "train-1"}),
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), end); err != nil {
		t.Fatalf("hype end error: %v", err)
	}
	row = store.row(channel + ":hypetrain")
	train = decodeStoredHypeTrain(row.state)
	if row.revision != 3 || train.Train.Phase != "ended" || train.Train.Level != 3 {
		t.Fatalf("hype end row=%#v train=%#v", row, train)
	}

	adChannel := "ad-ñ😀"
	adEvent := domain.OverlayInteractionEvent{
		ChannelID:        adChannel,
		SourceEventID:    "ad-1",
		SubscriptionType: "channel.ad_break.begin",
		Timestamp:        liveTime(0),
		Event: map[string]any{
			"started_at": liveTime(0), "duration_seconds": "60", "is_automatic": "false",
			"requester_user_id": "9", "requester_user_login": "editor",
		},
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), adEvent); err != nil {
		t.Fatalf("ad error: %v", err)
	}
	adRow := store.row(adChannel + ":adbreak")
	if adRow == nil || adRow.revision != 1 {
		t.Fatalf("ad row = %#v", adRow)
	}
	adStored := decodeStoredAdBreak(adRow.state)
	if adStored.Ad.Duration != 60 || adStored.Ad.Automatic || strings.Contains(encodedJSON(adRow.state), "editor") {
		t.Fatalf("ad state = %#v json=%s", adStored, encodedJSON(adRow.state))
	}
}

func TestClientTwitchGoalDelegationAndProviderErrors(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	store := newFakeStore()
	goal := &fakeGoalApplier{}
	client := newTestClient(store, goal, clock)
	event := domain.OverlayInteractionEvent{
		ChannelID:        "goal-ñ😀",
		SourceEventID:    "goal-receipt-ñ",
		SubscriptionType: "channel.goal.progress",
		Timestamp:        "2026-12-17T10:00:00.000Z",
		Event: map[string]any{
			"id": "g1", "type": "follower", "description": "Meta ñ😀",
			"current_amount": "430", "target_amount": "500", "started_at": "2026-12-17T09:00:00Z",
		},
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), event); err != nil {
		t.Fatalf("goal delegate error: %v", err)
	}
	if len(goal.calls) != 1 {
		t.Fatalf("goal calls = %d", len(goal.calls))
	}
	call := goal.calls[0]
	if call.channelID != "goal-ñ😀" || call.subscriptionType != "channel.goal.progress" ||
		call.at != "2026-12-17T10:00:00.000Z" || call.receipt != "goal-receipt-ñ" ||
		call.raw["description"] != "Meta ñ😀" {
		t.Fatalf("goal call = %#v", call)
	}
	if len(store.rows) != 0 {
		t.Fatalf("goal delegation must not write through interactions store")
	}

	want := errors.New("goal provider unavailable ñ")
	goal.err = want
	if err := client.ApplyOverlayInteractionEvent(context.Background(), event); !errors.Is(err, want) {
		t.Fatalf("goal err = %v, want provider error", err)
	}
	client.goals = nil
	if err := client.ApplyOverlayInteractionEvent(context.Background(), event); err == nil {
		t.Fatalf("missing goals dependency must fail")
	}
}

func TestClientPersistenceErrorsConcurrencyAndCancellation(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	loadErr := errors.New("mongo load unavailable ñ")
	store := newFakeStore()
	store.loadErr = loadErr
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	event := domain.OverlayInteractionEvent{
		ChannelID: "canal", SourceEventID: "r1", SubscriptionType: "channel.poll.begin",
		Timestamp: "2026-12-17T10:00:01.000Z", Event: pollRaw(0, 0),
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), event); !errors.Is(err, loadErr) {
		t.Fatalf("load err = %v", err)
	}
	store.loadErr = nil

	createErr := errors.New("mongo create unavailable")
	store.createErr = createErr
	if err := client.ApplyOverlayInteractionEvent(context.Background(), event); !errors.Is(err, createErr) {
		t.Fatalf("create err = %v", err)
	}
	store.createErr = nil

	updateErr := errors.New("mongo update unavailable")
	if err := client.ApplyOverlayInteractionEvent(context.Background(), event); err != nil {
		t.Fatalf("seed create error: %v", err)
	}
	store.updateErr = updateErr
	progress := event
	progress.SourceEventID = "r2"
	progress.SubscriptionType = "channel.poll.progress"
	progress.Timestamp = "2026-12-17T10:00:30.000Z"
	progress.Event = pollRaw(10, 5)
	if err := client.ApplyOverlayInteractionEvent(context.Background(), progress); !errors.Is(err, updateErr) {
		t.Fatalf("update err = %v", err)
	}
	store.updateErr = nil

	store.updateAlwaysMiss = true
	err := client.ApplyOverlayInteractionEvent(context.Background(), progress)
	if err == nil || err.Error() != "Concurrent interaction update; retry delivery" {
		t.Fatalf("interaction concurrency err = %v", err)
	}
	store.updateAlwaysMiss = false

	hypeStore := newFakeStore()
	hypeClient := newTestClient(hypeStore, &fakeGoalApplier{}, clock)
	hypeBegin := domain.OverlayInteractionEvent{
		ChannelID: "hype", SourceEventID: "h1", SubscriptionType: "channel.hype_train.begin",
		Timestamp: liveTime(1000), Event: hypeBeginRaw(map[string]any{"id": "train-1"}),
	}
	if err := hypeClient.ApplyOverlayInteractionEvent(context.Background(), hypeBegin); err != nil {
		t.Fatalf("hype seed error: %v", err)
	}
	hypeStore.updateAlwaysMiss = true
	hypeProgress := hypeBegin
	hypeProgress.SourceEventID = "h2"
	hypeProgress.SubscriptionType = "channel.hype_train.progress"
	hypeProgress.Timestamp = liveTime(2000)
	hypeProgress.Event = hypeBeginRaw(map[string]any{"id": "train-1", "total": int64(300)})
	err = hypeClient.ApplyOverlayInteractionEvent(context.Background(), hypeProgress)
	if err == nil || err.Error() != "Concurrent live state update; retry delivery" {
		t.Fatalf("live concurrency err = %v", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.ApplyOverlayInteractionEvent(canceled, event); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), domain.OverlayInteractionEvent{
		ChannelID: "x", SubscriptionType: "channel.poll.unknown", Timestamp: "2026-12-17T10:00:00Z", Event: map[string]any{},
	}); err == nil || err.Error() != "Invalid interaction event" {
		t.Fatalf("unknown event type err = %v", err)
	}
	if err := client.ApplyOverlayInteractionEvent(context.Background(), domain.OverlayInteractionEvent{}); err != nil {
		t.Fatalf("empty channel must be ignored: %v", err)
	}
	var nilClient *Client
	if err := nilClient.ApplyOverlayInteractionEvent(context.Background(), event); err == nil {
		t.Fatalf("nil client must fail")
	}
	noStore := &Client{}
	if err := noStore.ApplyOverlayInteractionEvent(context.Background(), event); err == nil {
		t.Fatalf("missing store must fail")
	}
}

func TestStateCodecsPreserveUTF8AndNulls(t *testing.T) {
	state, err := ParseInteraction("channel.poll.progress", pollRaw(20, 10), "2026-10-08T10:00:30Z", "receipt-ñ😀")
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	state.Revision = 3
	encoded := encodeInteractionState(state)
	decoded := decodeInteractionState(encoded)
	if decoded == nil || decoded.ID != state.ID || decoded.Title != state.Title || decoded.Receipt != state.Receipt ||
		decoded.Revision != 3 || len(decoded.Choices) != 2 || *decoded.Choices[0].ChannelPointsVotes != 0 {
		t.Fatalf("decoded interaction = %#v", decoded)
	}
	if encoded["deadline"] != "2026-10-08T10:02:00Z" || encoded["endedAt"] != nil || encoded["winnerId"] != nil {
		t.Fatalf("encoded null fields = %#v", encoded)
	}
	hype := ReduceHypeTrain(nil, mustHype(t, "channel.hype_train.begin", hypeBeginRaw(nil), liveTime(1000)), liveTime(1000), "h-ñ😀")
	hypeEncoded := encodeStoredHypeTrain(hype)
	hypeDecoded := decodeStoredHypeTrain(hypeEncoded)
	if hypeDecoded == nil || hypeDecoded.Train == nil || hypeDecoded.Train.ID != "train-ñ😀" ||
		hypeDecoded.Train.TopContributions[0].User.Name != "Áme😀" || hypeDecoded.Receipts[0] != "h-ñ😀" {
		t.Fatalf("decoded hype = %#v", hypeDecoded)
	}
	if hypeEncoded["cleared"] != nil || hypeEncoded["train"].(bson.M)["endedAt"] != nil {
		t.Fatalf("encoded hype nulls = %#v", hypeEncoded)
	}
}

func mustHype(t *testing.T, eventType string, raw map[string]any, occurredAt string) *HypeTrain {
	t.Helper()
	train, err := ParseHypeTrain(eventType, raw, occurredAt)
	if err != nil {
		t.Fatalf("ParseHypeTrain error: %v", err)
	}
	return train
}
