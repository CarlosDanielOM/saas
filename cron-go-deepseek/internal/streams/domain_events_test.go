package streams

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func domainEventAt(eventType string, at time.Time) DomainEvent {
	return DomainEvent{
		ID: bson.NewObjectID(), EventKey: "event:" + eventType, Source: "twitch-eventsub",
		Type: eventType, ChannelID: "channel-🎬", OccurredAt: at, JournaledAt: at,
		Payload: map[string]any{"event": map[string]any{}}, Metadata: map[string]any{},
	}
}

func TestApplyAnalyticsDomainEventLegacyBitsAndFollow(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	occurred := clock.now
	// Test source is ignored entirely.
	testEvent := domainEventAt("channel.follow.received", occurred)
	testEvent.Source = "twitch-eventsub-test"
	store := &fakeStore{}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	if err := svc.ApplyStreamAnalyticsDomainEvent(ctx, testEvent); err != nil {
		t.Fatal(err)
	}
	missingChannel := domainEventAt("channel.follow.received", occurred)
	missingChannel.ChannelID = ""
	if err := svc.ApplyStreamAnalyticsDomainEvent(ctx, missingChannel); err == nil {
		t.Fatal("missing channel must error")
	}

	// Legacy bits event with canonical row created at/before event is skipped.
	bitsEvent := domainEventAt("channel.bits.received", occurred)
	bitsEvent.Payload = map[string]any{"event": map[string]any{"bits": 100}}
	bitsEvent.Metadata = map[string]any{"originalEventType": "channel.cheer"}
	canonicalAt := occurred.Add(-time.Minute)
	skipStore := &fakeStore{}
	skipStore.canonicalBitsCreatedAtFn = func(_ context.Context, channelID string) (time.Time, bool, bool, error) {
		if channelID != "channel-🎬" {
			t.Fatalf("channel = %q", channelID)
		}
		return canonicalAt, true, true, nil
	}
	skipStore.findNewestInWindowFn = func(context.Context, string, time.Time) (*bson.ObjectID, error) {
		t.Fatal("skipped legacy bits must not touch metrics")
		return nil, nil
	}
	svcSkip := newTestService(skipStore, nil, nil, &fakeLogger{}, clock)
	if err := svcSkip.ApplyStreamAnalyticsDomainEvent(ctx, bitsEvent); err != nil {
		t.Fatal(err)
	}
	// Invalid canonical created_at also skips once the canonical row exists.
	skipStore.canonicalBitsCreatedAtFn = func(context.Context, string) (time.Time, bool, bool, error) {
		return time.Time{}, false, true, nil
	}
	if err := svcSkip.ApplyStreamAnalyticsDomainEvent(ctx, bitsEvent); err != nil {
		t.Fatal(err)
	}
	// No canonical row records bits with rounded quantity.
	recordStore := &fakeStore{}
	var metricQuantity float64
	var metricField string
	recordStore.canonicalBitsCreatedAtFn = func(context.Context, string) (time.Time, bool, bool, error) {
		return time.Time{}, false, false, nil
	}
	recordStore.findNewestInWindowFn = func(context.Context, string, time.Time) (*bson.ObjectID, error) {
		id := bson.NewObjectID()
		return &id, nil
	}
	recordStore.incrementMetricKeyedFn = func(_ context.Context, _ bson.ObjectID, _, field string, quantity float64, eventKey string, at time.Time) (bool, error) {
		metricField = field
		metricQuantity = quantity
		if eventKey != bitsEvent.EventKey || at != occurred {
			t.Fatal("unexpected metric receipt")
		}
		return true, nil
	}
	svcRecord := newTestService(recordStore, nil, nil, &fakeLogger{}, clock)
	bitsEvent.Payload["event"].(map[string]any)["bits"] = "100.6"
	if err := svcRecord.ApplyStreamAnalyticsDomainEvent(ctx, bitsEvent); err != nil {
		t.Fatal(err)
	}
	if metricField != "bits" || metricQuantity != 101 {
		t.Fatalf("bits metric = %v %v", metricField, metricQuantity)
	}

	// Follow event writes one follow quantity at event time.
	followStore := &fakeStore{}
	recordStore.findNewestInWindowFn = nil
	var followQty float64
	var followAt time.Time
	followStore.findNewestInWindowFn = func(context.Context, string, time.Time) (*bson.ObjectID, error) {
		id := bson.NewObjectID()
		return &id, nil
	}
	followStore.incrementMetricKeyedFn = func(_ context.Context, _ bson.ObjectID, _, field string, quantity float64, _ string, at time.Time) (bool, error) {
		if field != "follows" {
			t.Fatalf("field = %q", field)
		}
		followQty = quantity
		followAt = at
		return true, nil
	}
	svcFollow := newTestService(followStore, nil, nil, &fakeLogger{}, clock)
	if err := svcFollow.ApplyStreamAnalyticsDomainEvent(ctx, domainEventAt("channel.follow.received", occurred)); err != nil {
		t.Fatal(err)
	}
	if followQty != 1 || followAt != occurred {
		t.Fatalf("follow = %v %v", followQty, followAt)
	}
}

func TestApplyAnalyticsDomainEventSubscriptionLedgerAndWidgetRefresh(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	occurred := clock.now
	store := &fakeStore{}
	var inserted Ledger
	store.insertLedgerFn = func(_ context.Context, ledger Ledger, _ time.Time) error {
		inserted = ledger
		return nil
	}
	refreshes := []string{}
	store.publishWidgetRefreshFn = func(_ context.Context, channelID string) error {
		refreshes = append(refreshes, channelID)
		return nil
	}
	var subsQuantity float64
	store.findNewestInWindowFn = func(context.Context, string, time.Time) (*bson.ObjectID, error) {
		id := bson.NewObjectID()
		return &id, nil
	}
	store.incrementMetricKeyedFn = func(_ context.Context, _ bson.ObjectID, _, field string, quantity float64, _ string, _ time.Time) (bool, error) {
		if field != "subs" {
			t.Fatalf("field = %q", field)
		}
		subsQuantity = quantity
		return true, nil
	}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	event := domainEventAt("channel.subscription.received", occurred)
	event.Payload = map[string]any{"event": map[string]any{
		"broadcaster_user_login": "streamer_日本", "broadcaster_user_name": "配信者🎬",
		"user_id": "user-1", "user_login": "игрок🎬", "user_name": "Игрок 🎬",
		"tier": "1000", "is_gift": false,
	}}
	if err := svc.ApplyStreamAnalyticsDomainEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if inserted.StreamerLogin != "streamer_日本" || inserted.UserLogin != "игрок🎬" || inserted.SubTierRaw != "1000" || inserted.SubTierNormalized != "tier1" {
		t.Fatalf("ledger = %+v", inserted)
	}
	if len(refreshes) != 1 || refreshes[0] != "channel-🎬" || subsQuantity != 1 {
		t.Fatalf("refeshes=%v subs=%v", refreshes, subsQuantity)
	}

	// Gifted uses total rounded quantity and tier from sub_tier fallback.
	store.insertLedgerFn = nil
	eventGift := domainEventAt("channel.subscription.gifted", occurred)
	eventGift.Payload = map[string]any{"event": map[string]any{"total": "3", "sub_tier": "2000"}}
	if err := svc.ApplyStreamAnalyticsDomainEvent(ctx, eventGift); err != nil {
		t.Fatal(err)
	}
	if subsQuantity != 3 {
		t.Fatalf("gift quantity = %v", subsQuantity)
	}

	// Subscription ended ends the active ledger and refreshes widgets.
	activeID := bson.NewObjectID()
	var endedID bson.ObjectID
	var endedKey string
	store.findLatestLedgerFn = func(context.Context, string, string, string) (*Ledger, error) {
		return &Ledger{ID: activeID, Status: "active", LastEventAt: occurred.Add(-time.Hour)}, nil
	}
	store.endActiveLedgerFn = func(_ context.Context, ledger *Ledger, eventKey string, endedAt time.Time) error {
		endedID = ledger.ID
		endedKey = eventKey
		if endedAt != occurred {
			t.Fatal("endedAt mismatch")
		}
		return nil
	}
	eventEnded := domainEventAt("channel.subscription.ended", occurred)
	eventEnded.Payload = map[string]any{"event": map[string]any{"user_id": "user-1"}}
	if err := svc.ApplyStreamAnalyticsDomainEvent(ctx, eventEnded); err != nil {
		t.Fatal(err)
	}
	if endedID != activeID || endedKey != eventEnded.EventKey || len(refreshes) != 2 {
		t.Fatalf("ended=%v key=%q refreshes=%v", endedID, endedKey, refreshes)
	}
}

func TestApplyAnalyticsDomainEventStreamLifecycleAndGrowthObservation(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	occurred := clock.now
	store := &fakeStore{}
	var created CreateSessionInput
	store.createLiveSessionFn = func(_ context.Context, input CreateSessionInput) (*Session, error) {
		created = input
		return &Session{ID: bson.NewObjectID(), ChannelID: input.ChannelID, StreamID: input.StreamID, StartedAt: input.StartedAt, Status: "live"}, nil
	}
	growth := &fakeGrowth{}
	svc := newTestService(store, nil, growth, &fakeLogger{}, clock)
	event := domainEventAt("stream.started", occurred)
	event.StreamID = "stream-from-envelope"
	event.Payload = map[string]any{"event": map[string]any{
		"id": "raw-stream-🎬", "broadcaster_user_login": "streamer_日本",
		"started_at": "2026-09-05T11:30:00.000Z",
	}}
	event.Metadata = map[string]any{
		"originalEventType": "stream.online",
		"messageTimestamp":  "2026-09-05T11:30:01.000Z",
		"staleRetry":        false,
	}
	if err := svc.ApplyStreamAnalyticsDomainEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if created.StreamID != "stream-from-envelope" || created.Channel != "streamer_日本" || created.StartedAt != time.Date(2026, 9, 5, 11, 30, 0, 0, time.UTC) ||
		created.EventKey != event.EventKey || created.ReopenClosed == nil || *created.ReopenClosed {
		t.Fatalf("created stream input = %+v", created)
	}
	if len(growth.online) != 1 {
		t.Fatalf("growth online observations = %d", len(growth.online))
	}
	obs := growth.online[0]
	if obs.EventKey != event.EventKey || obs.StreamID != "stream-from-envelope" || obs.PayloadID != "raw-stream-🎬" || obs.MetadataMessageTimestamp != "2026-09-05T11:30:01.000Z" || obs.StaleRetry {
		t.Fatalf("online observation = %+v", obs)
	}

	// stream.ended delegates to offline recording with the event key.
	var offlineKey string
	store.getSessionByEventKeyFn = func(_ context.Context, channelID, eventKey string) (*Session, error) {
		offlineKey = eventKey
		summaryAt := occurred
		clipsAt := occurred
		return &Session{
			ID: bson.NewObjectID(), ChannelID: channelID, StreamID: "s", StartedAt: occurred.Add(-time.Hour),
			Status: "offline", OfflineSummaryEnqueuedAt: &summaryAt, OfflineClipsCompletedAt: &clipsAt,
		}, nil
	}
	ended := domainEventAt("stream.ended", occurred)
	if err := svc.ApplyStreamAnalyticsDomainEvent(ctx, ended); err != nil {
		t.Fatal(err)
	}
	if offlineKey != ended.EventKey {
		t.Fatalf("offline key = %q", offlineKey)
	}
}

func TestApplyTimelineDomainEventRaidMultibyteAndLegacySkip(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	occurred := clock.now
	store := &fakeStore{}
	var moment TimelineMoment
	store.recordTimelineMomentFn = func(_ context.Context, input TimelineMoment) error {
		moment = input
		return nil
	}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	raid := domainEventAt("channel.raid.received", occurred)
	raid.Payload = map[string]any{"event": map[string]any{
		"from_broadcaster_user_name": "襲撃者🎬", "viewers": 40,
	}}
	if err := svc.ApplyTimelineDomainEvent(ctx, raid); err != nil {
		t.Fatal(err)
	}
	if moment.Kind != "raid" || moment.Label != "襲撃者🎬" || moment.Value != 40 || moment.EventID != raid.EventKey || moment.At != occurred {
		t.Fatalf("raid moment = %+v", moment)
	}
	// Gift event uses total quantity; sub message counts zero.
	gift := domainEventAt("channel.subscription.gifted", occurred)
	gift.Payload = map[string]any{"event": map[string]any{"total": 4, "user_name": "Подарок🎬"}}
	moment = TimelineMoment{}
	if err := svc.ApplyTimelineDomainEvent(ctx, gift); err != nil {
		t.Fatal(err)
	}
	if moment.Kind != "gift" || moment.Value != 4 || moment.Label != "Подарок🎬" {
		t.Fatalf("gift moment = %+v", moment)
	}
	subMsg := domainEventAt("channel.subscription.received", occurred)
	subMsg.Metadata = map[string]any{"originalEventType": "channel.subscription.message"}
	subMsg.Payload = map[string]any{"event": map[string]any{"user_login": "viewer"}}
	moment = TimelineMoment{}
	if err := svc.ApplyTimelineDomainEvent(ctx, subMsg); err != nil {
		t.Fatal(err)
	}
	if moment.Kind != "sub" || moment.Value != 0 {
		t.Fatalf("sub message moment = %+v", moment)
	}
	// Test source, unknown type, and negative values are ignored.
	called := false
	store.recordTimelineMomentFn = func(context.Context, TimelineMoment) error {
		called = true
		return nil
	}
	testSource := domainEventAt("channel.raid.received", occurred)
	testSource.Source = "twitch-eventsub-test"
	if err := svc.ApplyTimelineDomainEvent(ctx, testSource); err != nil {
		t.Fatal(err)
	}
	unknown := domainEventAt("channel.chat.message", occurred)
	if err := svc.ApplyTimelineDomainEvent(ctx, unknown); err != nil {
		t.Fatal(err)
	}
	negative := domainEventAt("channel.bits.received", occurred)
	negative.Payload = map[string]any{"event": map[string]any{"bits": -5}}
	if err := svc.ApplyTimelineDomainEvent(ctx, negative); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("ignored timeline events must not record moments")
	}

	// Legacy bits timeline event consults the canonical subscription guard.
	legacy := domainEventAt("channel.bits.received", occurred)
	legacy.Metadata = map[string]any{"originalEventType": "channel.bit.use"}
	legacy.Payload = map[string]any{"event": map[string]any{"bits": 10}}
	guardErr := &fakeStore{canonicalBitsCreatedAtFn: func(context.Context, string) (time.Time, bool, bool, error) {
		return time.Time{}, false, false, errors.New("mongo unavailable")
	}}
	svcGuardErr := newTestService(guardErr, nil, nil, &fakeLogger{}, clock)
	if err := svcGuardErr.ApplyTimelineDomainEvent(ctx, legacy); err == nil {
		t.Fatal("canonical subscription query error must propagate")
	}
}
