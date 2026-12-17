package streams

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

func ptrBool(v bool) *bool { return &v }

func newTestService(store Store, queues Enqueuer, growth GrowthRecorder, log platform.Logger, clock Clock) *Service {
	return NewService(Deps{
		Store: store, Queues: queues, Growth: growth, Log: log, Clock: clock,
		CachedLiveBoardMaxAgeMs: 60000,
	})
}

func TestRecordStreamOnlineCreatesWithUtf8SyntheticIDAndDeduplicates(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	started := clock.now
	store := &fakeStore{}
	store.hasSessionEventKeyFn = func(_ context.Context, channelID, eventKey string) (bool, error) {
		if channelID != "channel-é🎬" || eventKey != "online:1" {
			t.Fatalf("exists filter = %q %q", channelID, eventKey)
		}
		return false, nil
	}
	var created CreateSessionInput
	store.createLiveSessionFn = func(_ context.Context, input CreateSessionInput) (*Session, error) {
		created = input
		return &Session{ID: bson.NewObjectID(), ChannelID: input.ChannelID, StreamID: input.StreamID, StartedAt: input.StartedAt, Status: "live"}, nil
	}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	applied, err := svc.RecordStreamOnlineEvent(ctx, OnlineInput{
		ChannelID: "channel-é🎬", Channel: "streamer-日本", StartedAt: &started, EventKey: "online:1",
	})
	if err != nil || !applied {
		t.Fatalf("online = %v, %v; want true,nil", applied, err)
	}
	wantStreamID := "stream-channel-é🎬-" + strconv.FormatInt(started.UnixMilli(), 10)
	if created.StreamID != wantStreamID || created.StartedAt != started || created.Channel != "streamer-日本" {
		t.Fatalf("created = %+v, want stream %q", created, wantStreamID)
	}
	if created.EventKey != "online:1" || created.FilterStatus != "live" || created.FilterEndedAt != nil {
		t.Fatalf("created filters/event key = %+v", created)
	}

	// Replay returns false before any other query.
	store2 := &fakeStore{}
	store2.hasSessionEventKeyFn = func(context.Context, string, string) (bool, error) { return true, nil }
	store2.findSessionChanStreamFn = func(context.Context, string, string) (*Session, error) {
		t.Fatal("replay must not read sessions")
		return nil, nil
	}
	svc2 := newTestService(store2, nil, nil, &fakeLogger{}, clock)
	if applied, err := svc2.RecordStreamOnlineEvent(ctx, OnlineInput{ChannelID: "c", StartedAt: &started, EventKey: "online:1"}); err != nil || applied {
		t.Fatalf("replay = %v,%v; want false,nil", applied, err)
	}
}

func TestRecordStreamOnlineRepairsSnapshotOrphanAndRespectsClosed(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	started := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	sessionID := bson.NewObjectID()
	ended := started.Add(10 * time.Minute)
	orphan := &Session{
		ID: sessionID, ChannelID: "channel", StreamID: "stream", StartedAt: started, EndedAt: &ended,
		Status: "orphaned", ClosureSource: "snapshot", ConsecutiveOfflineChecks: 2,
	}
	store := &fakeStore{
		findSessionChanStreamFn: func(context.Context, string, string) (*Session, error) { return orphan, nil },
	}
	var recoverArg bool
	store.addClosedOnlineFn = func(_ context.Context, session *Session, channel, eventKey string, recover bool, now time.Time) (bool, error) {
		if session.ID != sessionID || channel != "streamer" || eventKey != "online:ev" {
			t.Fatalf("unexpected receipt update args")
		}
		recoverArg = recover
		if recover {
			session.Status = "live"
			session.EndedAt = nil
			session.ConsecutiveOfflineChecks = 0
			session.AppliedDomainEventKeys = append(session.AppliedDomainEventKeys, eventKey)
		}
		return true, nil
	}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	applied, err := svc.RecordStreamOnlineEvent(ctx, OnlineInput{
		ChannelID: "channel", Channel: "streamer", StreamID: "stream", StartedAt: &started, EventKey: "online:ev",
	})
	if err != nil || applied {
		t.Fatalf("online = %v,%v; want false,nil", applied, err)
	}
	if !recoverArg {
		t.Fatal("eligible snapshot orphan must be repaired")
	}
	if orphan.Status != "live" || orphan.EndedAt != nil || orphan.ConsecutiveOfflineChecks != 0 {
		t.Fatalf("orphan not repaired: %+v", orphan)
	}

	// closed offline session with reopenClosed=false records receipt and stays closed.
	offlineID := bson.NewObjectID()
	offline := &Session{ID: offlineID, ChannelID: "channel", StreamID: "stream", StartedAt: started, EndedAt: &ended, Status: "offline"}
	store2 := &fakeStore{findSessionChanStreamFn: func(context.Context, string, string) (*Session, error) { return offline, nil }}
	calledAdd := false
	store2.addClosedOnlineFn = func(_ context.Context, s *Session, channel, eventKey string, recover bool, now time.Time) (bool, error) {
		calledAdd = true
		if recover {
			t.Fatal("offline session must not be treated as a snapshot repair")
		}
		s.AppliedDomainEventKeys = append(s.AppliedDomainEventKeys, eventKey)
		return true, nil
	}
	svc2 := newTestService(store2, nil, nil, &fakeLogger{}, clock)
	applied, err = svc2.RecordStreamOnlineEvent(ctx, OnlineInput{
		ChannelID: "channel", StreamID: "stream", StartedAt: &started, EventKey: "online:later", ReopenClosed: ptrBool(false),
	})
	if err != nil || applied || !calledAdd || offline.Status != "offline" {
		t.Fatalf("closed online = %v,%v add=%v status=%s", applied, err, calledAdd, offline.Status)
	}
}

func TestRecordStreamOnlineHistoricalBehindNewerAndOrphanOld(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 13, 0, 0, 0, time.UTC)}
	started := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	newerStarted := time.Date(2026, 9, 5, 13, 0, 0, 0, time.UTC)
	store := &fakeStore{
		findNewerSessionFn: func(_ context.Context, channelID, streamID string, at time.Time) (*Session, error) {
			return &Session{ID: bson.NewObjectID(), ChannelID: channelID, StreamID: "newer", StartedAt: newerStarted, Status: "live"}, nil
		},
	}
	var historical HistoricalSessionInput
	store.upsertHistoricalFn = func(_ context.Context, input HistoricalSessionInput) (bool, error) {
		historical = input
		return true, nil
	}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	applied, err := svc.RecordStreamOnlineEvent(ctx, OnlineInput{
		ChannelID: "channel", Channel: "streamer", StreamID: "older", StartedAt: &started, EventKey: "online:old",
	})
	if err != nil || applied {
		t.Fatalf("historical online = %v,%v", applied, err)
	}
	if historical.DurationMinutes != 60 || historical.EndedAt != newerStarted || historical.EventKey != "online:old" {
		t.Fatalf("historical input = %+v", historical)
	}

	// Different live stream orphans the old session, reports growth and queues a summary.
	oldStart := time.Date(2026, 9, 5, 11, 0, 0, 0, time.UTC)
	oldLive := &Session{ID: bson.NewObjectID(), ChannelID: "channel", StreamID: "old", StartedAt: oldStart, Status: "live"}
	store2 := &fakeStore{
		findLiveSessionFn: func(context.Context, string) (*Session, error) { return oldLive, nil },
		orphanLiveSessionFn: func(_ context.Context, s *Session, at time.Time) (bool, error) {
			if s.ID != oldLive.ID || at != started {
				t.Fatal("unexpected orphan args")
			}
			return true, nil
		},
	}
	growth := &fakeGrowth{}
	queues := &fakeQueues{}
	svc2 := newTestService(store2, queues, growth, &fakeLogger{}, clock)
	applied, err = svc2.RecordStreamOnlineEvent(ctx, OnlineInput{
		ChannelID: "channel", Channel: "streamer", StreamID: "new", StartedAt: &started,
	})
	if err != nil || !applied {
		t.Fatalf("orphaning online = %v,%v", applied, err)
	}
	if len(growth.ended) != 1 || growth.ended[0] != "channel" {
		t.Fatalf("growth ended = %v", growth.ended)
	}
	if len(queues.summaryInputs) != 1 {
		t.Fatalf("summary enqueues = %d", len(queues.summaryInputs))
	}
	in := queues.summaryInputs[0]
	if in.Reason != "superseded_live_session" || in.RequestedBy != "recordStreamOnlineEvent" || in.SessionID != oldLive.ID.Hex() || in.NotBeforeUnix != clock.now.UnixMilli()/1000+120 {
		t.Fatalf("summary input = %+v", in)
	}
}

func TestRecordStreamOfflinePrerequisiteAndSnapshotRepairSteps(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 14, 0, 0, 0, time.UTC)}
	ended := time.Date(2026, 9, 5, 14, 0, 0, 0, time.UTC)

	// Missing session with event key defers with exact prerequisite string.
	empty := &fakeStore{}
	svc := newTestService(empty, &fakeQueues{}, &fakeGrowth{}, &fakeLogger{}, clock)
	err := svc.RecordStreamOfflineEvent(ctx, OfflineInput{ChannelID: "channel", EndedAt: &ended, EventKey: "offline:ev"})
	var prereq *PrerequisiteMissingError
	if !errors.As(err, &prereq) || prereq.Prerequisite != "stream-session:channel:2026-09-05T14:00:00.000Z" {
		t.Fatalf("prerequisite error = %v", err)
	}
	// Without an event key an absent session is a benign no-op.
	if err := svc.RecordStreamOfflineEvent(ctx, OfflineInput{ChannelID: "channel", EndedAt: &ended}); err != nil {
		t.Fatalf("unkeyed absent offline = %v", err)
	}

	// A snapshot orphan inside the narrow window finalizes and queues both jobs in order.
	started := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	sessionID := bson.NewObjectID()
	active := &Session{
		ID: sessionID, ChannelID: "channel", Channel: "streamer-🎬", StreamID: "stream",
		StartedAt: started, EndedAt: &ended, Status: "orphaned", ClosureSource: "snapshot", ConsecutiveOfflineChecks: 2, Bits: 42,
	}
	store := &fakeStore{}
	store.findOfflineActiveFn = func(_ context.Context, channelID string, endedAt time.Time, repair string) (*Session, error) {
		if channelID != "channel" || endedAt != ended || repair != "" {
			t.Fatal("unexpected active query")
		}
		return active, nil
	}
	store.markSessionOfflineFn = func(_ context.Context, s *Session, at time.Time, eventKey string) (bool, error) {
		if s.ID != sessionID || at != ended || eventKey != "offline:ev" {
			t.Fatal("unexpected offline update")
		}
		return true, nil
	}
	store.setOfflineStepReceiptFn = func(_ context.Context, id bson.ObjectID, eventKey, step string, at time.Time) (bool, error) {
		if id != sessionID || eventKey != "offline:ev" {
			t.Fatal("unexpected receipt identity")
		}
		if step == "offline_summary_enqueued_at" {
			active.OfflineSummaryEnqueuedAt = &at
		} else {
			active.OfflineClipsCompletedAt = &at
		}
		return true, nil
	}
	store.findClipConfigFn = func(context.Context, string) (*ClipRecommendationConfig, error) {
		return &ClipRecommendationConfig{AutoAnalyzeEnabled: true}, nil
	}
	store.findUserPlanFn = func(context.Context, string) (string, bool, error) { return "pro", true, nil }
	growth := &fakeGrowth{}
	queues := &fakeQueues{}
	svc2 := newTestService(store, queues, growth, &fakeLogger{}, clock)
	if err := svc2.RecordStreamOfflineEvent(ctx, OfflineInput{ChannelID: "channel", EndedAt: &ended, EventKey: "offline:ev"}); err != nil {
		t.Fatalf("offline: %v", err)
	}
	if len(queues.summaryInputs) != 1 || len(queues.clipInputs) != 1 {
		t.Fatalf("enqueues summary=%d clip=%d", len(queues.summaryInputs), len(queues.clipInputs))
	}
	if queues.clipInputs[0].DurationMinutes != 120 || queues.clipInputs[0].Channel != "streamer-🎬" || queues.clipInputs[0].NotBeforeUnix != clock.now.UnixMilli()/1000+300 {
		t.Fatalf("clip input = %+v", queues.clipInputs[0])
	}
	// Snapshot-closed orphans were already reported when they closed; only a live
	// session closed by this call records stream end (stream_analytics.ts).
	if len(growth.ended) != 0 || active.Bits != 42 || active.OfflineSummaryEnqueuedAt == nil || active.OfflineClipsCompletedAt == nil {
		t.Fatalf("session/growth after offline = %+v growth=%v", active, growth.ended)
	}

	// Replay resumes only the missing step using the persisted applied session.
	replay := *active
	replay.OfflineSummaryEnqueuedAt = &clock.now
	replay.OfflineClipsCompletedAt = nil
	storeReplay := &fakeStore{}
	storeReplay.getSessionByEventKeyFn = func(context.Context, string, string) (*Session, error) { return &replay, nil }
	storeReplay.findClipConfigFn = func(context.Context, string) (*ClipRecommendationConfig, error) {
		return &ClipRecommendationConfig{AutoAnalyzeEnabled: false}, nil
	}
	storeReplay.setOfflineStepReceiptFn = func(_ context.Context, _ bson.ObjectID, _, step string, _ time.Time) (bool, error) {
		if step != "offline_clips_completed_at" {
			t.Fatalf("replay wrote unexpected step %q", step)
		}
		return true, nil
	}
	queuesReplay := &fakeQueues{}
	svc3 := newTestService(storeReplay, queuesReplay, growth, &fakeLogger{}, clock)
	if err := svc3.RecordStreamOfflineEvent(ctx, OfflineInput{ChannelID: "channel", EndedAt: &ended, EventKey: "offline:ev"}); err != nil {
		t.Fatalf("replay offline: %v", err)
	}
	if len(queuesReplay.summaryInputs) != 0 || len(queuesReplay.clipInputs) != 0 {
		t.Fatal("replay must not re-enqueue completed/disabled steps")
	}
}

func TestRecordStreamOfflineLiveSessionRecordsGrowthEnd(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 14, 0, 0, 0, time.UTC)}
	ended := clock.now
	started := time.Date(2026, 9, 5, 12, 30, 0, 0, time.UTC)
	id := bson.NewObjectID()
	active := &Session{ID: id, ChannelID: "channel", Channel: "streamer-🎬", StreamID: "stream", StartedAt: started, Status: "live"}
	store := &fakeStore{
		findOfflineActiveFn: func(context.Context, string, time.Time, string) (*Session, error) { return active, nil },
		markSessionOfflineFn: func(_ context.Context, s *Session, at time.Time, eventKey string) (bool, error) {
			if s.ID != id || at != ended || eventKey != "offline:live" {
				t.Fatal("unexpected offline update args")
			}
			return true, nil
		},
		setOfflineStepReceiptFn: func(context.Context, bson.ObjectID, string, string, time.Time) (bool, error) { return true, nil },
	}
	growth := &fakeGrowth{}
	svc := newTestService(store, &fakeQueues{}, growth, &fakeLogger{}, clock)
	if err := svc.RecordStreamOfflineEvent(ctx, OfflineInput{ChannelID: "channel", EndedAt: &ended, EventKey: "offline:live"}); err != nil {
		t.Fatalf("offline live: %v", err)
	}
	if len(growth.ended) != 1 || growth.ended[0] != "channel" {
		t.Fatalf("growth ended = %v, want [channel]", growth.ended)
	}
}

func TestRecordStreamOfflineAmbiguousAndEnqueueFailure(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 14, 0, 0, 0, time.UTC)}
	ended := time.Date(2026, 9, 5, 14, 0, 0, 0, time.UTC)
	started := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	id := bson.NewObjectID()
	active := &Session{ID: id, ChannelID: "channel", StreamID: "stream", StartedAt: started, Status: "live"}
	store := &fakeStore{
		findOfflineActiveFn:  func(context.Context, string, time.Time, string) (*Session, error) { return active, nil },
		findAmbiguousNewerFn: func(context.Context, string, bson.ObjectID, time.Time, time.Time) (bool, error) { return true, nil },
	}
	svc := newTestService(store, &fakeQueues{}, &fakeGrowth{}, &fakeLogger{}, clock)
	err := svc.RecordStreamOfflineEvent(ctx, OfflineInput{ChannelID: "channel", EndedAt: &ended, EventKey: "offline:ev"})
	var prereq *PrerequisiteMissingError
	if !errors.As(err, &prereq) || prereq.Prerequisite != "ambiguous-stream-session:channel" {
		t.Fatalf("ambiguous error = %v", err)
	}

	// Summary enqueue error propagates for keyed delivery and never records its receipt.
	store2 := &fakeStore{
		findOfflineActiveFn:  func(context.Context, string, time.Time, string) (*Session, error) { return active, nil },
		markSessionOfflineFn: func(context.Context, *Session, time.Time, string) (bool, error) { return true, nil },
	}
	store2.setOfflineStepReceiptFn = func(context.Context, bson.ObjectID, string, string, time.Time) (bool, error) {
		t.Fatal("failed enqueue must not write a receipt")
		return false, nil
	}
	queues := &fakeQueues{summaryFn: func(context.Context, SummaryEnqueueInput) (QueueResult, error) {
		return QueueResult{}, errors.New("summary queue unavailable")
	}}
	svc2 := newTestService(store2, queues, nil, &fakeLogger{}, clock)
	if err := svc2.RecordStreamOfflineEvent(ctx, OfflineInput{ChannelID: "channel", EndedAt: &ended, EventKey: "offline:ev"}); err == nil || !strings.Contains(err.Error(), "summary queue unavailable") {
		t.Fatalf("enqueue failure = %v", err)
	}
}

func TestSessionMetricProjectionPrerequisiteRaceAndMultibyte(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	occurred := clock.now
	store := &fakeStore{}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	_, err := svc.IncrementSessionMetricAtEventTime(ctx, MetricInput{
		ChannelID: "频道-🎬", OccurredAt: &occurred, EventKey: "metric:🎬", Field: "bits", Quantity: 5,
	})
	var prereq *PrerequisiteMissingError
	if !errors.As(err, &prereq) || prereq.Prerequisite != "metric-session:频道-🎬:2026-09-05T12:00:00.000Z" {
		t.Fatalf("metric prerequisite = %v", err)
	}
	if !utf8.ValidString(prereq.Prerequisite) {
		t.Fatal("prerequisite must stay valid UTF-8")
	}

	id := bson.NewObjectID()
	store.findNewestInWindowFn = func(context.Context, string, time.Time) (*bson.ObjectID, error) { return &id, nil }
	appliedKey := false
	store.incrementMetricKeyedFn = func(_ context.Context, sessionID bson.ObjectID, channelID, field string, quantity float64, eventKey string, at time.Time) (bool, error) {
		if sessionID != id || field != "bits" || quantity != 5 || eventKey != "metric:🎬" || at != occurred {
			t.Fatal("unexpected metric update args")
		}
		appliedKey = true
		return true, nil
	}
	outcome, err := svc.IncrementSessionMetricAtEventTime(ctx, MetricInput{
		ChannelID: "channel", OccurredAt: &occurred, EventKey: "metric:🎬", Field: "bits", Quantity: 5,
	})
	if err != nil || outcome != MetricApplied || !appliedKey {
		t.Fatalf("metric apply = %q,%v", outcome, err)
	}
	// Already-applied receipt wins over a changed time window.
	store.hasSessionEventKeyFn = func(context.Context, string, string) (bool, error) { return true, nil }
	outcome, err = svc.IncrementSessionMetricAtEventTime(ctx, MetricInput{
		ChannelID: "channel", OccurredAt: &occurred, EventKey: "metric:🎬", Field: "bits", Quantity: 5,
	})
	if err != nil || outcome != MetricAlreadyApplied {
		t.Fatalf("metric replay = %q,%v", outcome, err)
	}
	// Unkeyed callers keep the benign offline-window outcome.
	storeUnkeyed := &fakeStore{}
	svcUnkeyed := newTestService(storeUnkeyed, nil, nil, &fakeLogger{}, clock)
	outcome, err = svcUnkeyed.IncrementSessionMetricAtEventTime(ctx, MetricInput{ChannelID: "channel", Field: "follows", Quantity: 1})
	if err != nil || outcome != MetricIgnored {
		t.Fatalf("unkeyed metric = %q,%v", outcome, err)
	}
}

func TestSubscriptionLedgerUtf8AndDuplicateRace(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	subbed := clock.now
	store := &fakeStore{}
	var inserted Ledger
	store.insertLedgerFn = func(_ context.Context, ledger Ledger, now time.Time) error {
		inserted = ledger
		return nil
	}
	logger := &fakeLogger{}
	svc := newTestService(store, nil, nil, logger, clock)
	err := svc.RecordSubscriptionLedgerStart(ctx, LedgerStartInput{
		StreamerID: "streamer-日本", StreamerLogin: "  streamer_日本  ", UserID: "user-🎬",
		UserLogin: "  игрок🎬  ", UserName: "  Игрок 🎬  ", Tier: " 1000 ", SubbedAt: &subbed, EventKey: "sub:🎬",
	})
	if err != nil {
		t.Fatalf("ledger start: %v", err)
	}
	if inserted.StreamerLogin != "streamer_日本" || inserted.UserLogin != "игрок🎬" || inserted.UserName != "Игрок 🎬" {
		t.Fatalf("ledger UTF-8 trim/values = %+v", inserted)
	}
	if inserted.SubTierRaw != "1000" || inserted.SubTierNormalized != "tier1" || len(inserted.AppliedEventKeys) != 1 || inserted.EventKey != "sub:🎬" {
		t.Fatalf("ledger normalization = %+v", inserted)
	}

	// Duplicate-key race succeeds only when the same event key is already applied.
	store.insertLedgerFn = func(context.Context, Ledger, time.Time) error { return ErrDuplicateKey }
	keyChecks := 0
	store.hasLedgerEventKeyFn = func(context.Context, string) (bool, error) {
		keyChecks++
		return keyChecks > 1, nil
	}
	if err := svc.RecordSubscriptionLedgerStart(ctx, LedgerStartInput{
		StreamerID: "streamer", UserID: "user", SubbedAt: &subbed, EventKey: "sub:🎬",
	}); err != nil {
		t.Fatalf("duplicate applied ledger = %v", err)
	}
	if keyChecks != 2 {
		t.Fatalf("duplicate key checks = %d, want 2", keyChecks)
	}

	// Unknown multibyte tier logs the exact value without truncation.
	store2 := &fakeStore{}
	store2.findNewestInWindowFn = func(context.Context, string, time.Time) (*bson.ObjectID, error) {
		id := bson.NewObjectID()
		return &id, nil
	}
	svc2 := newTestService(store2, nil, nil, logger, clock)
	if err := svc2.RecordStreamSubEvent(ctx, SubInput{ChannelID: "channel-🎬", Tier: "абонемент🎬", Quantity: 2, OccurredAt: &subbed}); err != nil {
		t.Fatalf("sub event: %v", err)
	}
	foundWarn := false
	for _, record := range logger.records {
		if record.level == platform.LogLevelWarn && record.message == "Unknown subscription tier while recording stream analytics" {
			foundWarn = true
			if record.fields["tier"] != "абонемент🎬" || record.fields["channelID"] != "channel-🎬" {
				t.Fatalf("warn fields = %+v", record.fields)
			}
		}
	}
	if !foundWarn {
		t.Fatal("missing unknown tier warning")
	}
}

func TestMessageEventMultibyteEmotesAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	received := clock.now
	sessionID := bson.NewObjectID()
	messageCalls := 0
	store := &fakeStore{}
	store.incrementLiveMessageFn = func(_ context.Context, channelID string, quantity float64) (*MessageSession, error) {
		messageCalls++
		wantQuantity := 2.0
		if messageCalls == 2 {
			wantQuantity = 1
		}
		if channelID != "channel-🎬" || quantity != wantQuantity {
			t.Fatalf("message increment channel=%q quantity=%v", channelID, quantity)
		}
		return &MessageSession{ID: sessionID, StartedAt: clock.now.Add(-time.Hour)}, nil
	}
	var participantUser, activityLabel string
	var emotes []EmoteAggregate
	store.recordTimelineParticipantFn = func(_ context.Context, _ string, id bson.ObjectID, _ time.Time, userID string, _ time.Time) error {
		if id != sessionID {
			t.Fatal("wrong participant session")
		}
		participantUser = userID
		return nil
	}
	store.captureStreamActivityFn = func(_ context.Context, input ActivityCapture) error {
		activityLabel = input.ActorLabel
		emotes = input.Emotes
		if input.Session == nil || input.Session.ID != sessionID || input.Kind != "message" || input.EventID != "msg:🎬" {
			t.Fatalf("activity input = %+v", input)
		}
		return nil
	}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	longEmote := strings.Repeat("🎬", 70)
	message := &ChatMessage{Fragments: []ChatFragment{
		{Type: "emote", Text: "雪だるま🎬", Emote: &ChatEmote{ID: "25"}},
		{Type: "text", Text: "hello"},
		{Type: "emote", Text: "café", Emote: &ChatEmote{ID: "25"}},
		{Type: "emote", Text: "é", Emote: &ChatEmote{ID: longEmote}},
	}}
	if err := svc.RecordStreamMessageEvent(ctx, MessageInput{
		ChannelID: "  channel-🎬  ", Quantity: 2, UserID: "user-🎬", ReceivedAt: &received,
		MessageID: "msg:🎬", ActorLabel: "Игрок🎬", Message: message,
	}); err != nil {
		t.Fatalf("message event: %v", err)
	}
	if participantUser != "" {
		// Keyed messages record activity; timeline participant is for unkeyed messages only.
		t.Fatal("keyed message must not record legacy participant")
	}
	if activityLabel != "Игрок🎬" || len(emotes) != 2 || emotes[0].Key != "twitch:25" || emotes[0].Count != 2 {
		t.Fatalf("emotes/label = %+v %q", emotes, activityLabel)
	}
	if !utf8.ValidString(emotes[1].Key) || utf8.RuneCountInString(emotes[1].Key) != len("twitch:")+64 {
		t.Fatalf("emote key rune bound/split = %q", emotes[1].Key)
	}
	if err := svc.RecordStreamMessageEvent(ctx, MessageInput{
		ChannelID: "channel-🎬", UserID: "user-🎬", ReceivedAt: &received,
	}); err != nil {
		t.Fatalf("unkeyed message: %v", err)
	}
	if participantUser != "user-🎬" {
		t.Fatalf("participant user = %q", participantUser)
	}

	// Provider/storage error is logged and swallowed for message recording.
	logger := &fakeLogger{}
	storeErr := &fakeStore{incrementLiveMessageFn: func(context.Context, string, float64) (*MessageSession, error) {
		return nil, errors.New("Mongo unavailable")
	}}
	svcErr := newTestService(storeErr, nil, nil, logger, clock)
	if err := svcErr.RecordStreamMessageEvent(ctx, MessageInput{ChannelID: "channel"}); err != nil {
		t.Fatalf("message error must be swallowed: %v", err)
	}
	if len(logger.records) == 0 || logger.records[0].level != platform.LogLevelError {
		t.Fatal("message storage error must be logged")
	}
}

func TestClipRecommendationDecisionAndErrors(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	store := &fakeStore{
		findClipConfigFn: func(context.Context, string) (*ClipRecommendationConfig, error) {
			return &ClipRecommendationConfig{AutoAnalyzeEnabled: true}, nil
		},
		findUserPlanFn: func(context.Context, string) (string, bool, error) { return "pro", true, nil },
	}
	queues := &fakeQueues{}
	svc := newTestService(store, queues, nil, &fakeLogger{}, clock)
	if err := svc.enqueueAutomaticClipRecommendationJob(ctx, ClipEnqueueInput{ChannelID: "channel", SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	if len(queues.clipInputs) != 1 || queues.clipInputs[0].DurationMinutes != 60 || queues.clipInputs[0].NotBeforeUnix != clock.now.UnixMilli()/1000+300 {
		t.Fatalf("clip input = %+v", queues.clipInputs)
	}
	// Opt-out and non-pro are intentional no-ops.
	store.findUserPlanFn = func(context.Context, string) (string, bool, error) { return "premium", true, nil }
	if err := svc.enqueueAutomaticClipRecommendationJob(ctx, ClipEnqueueInput{ChannelID: "channel"}); err != nil {
		t.Fatal(err)
	}
	if len(queues.clipInputs) != 1 {
		t.Fatal("non-pro channel must not enqueue clips")
	}
	// Config failure propagates only when requested.
	store.findClipConfigFn = func(context.Context, string) (*ClipRecommendationConfig, error) {
		return nil, errors.New("Config unavailable")
	}
	if err := svc.enqueueAutomaticClipRecommendationJob(ctx, ClipEnqueueInput{ChannelID: "channel", PropagateErrors: true}); err == nil || !strings.Contains(err.Error(), "Config unavailable") {
		t.Fatalf("propagated config error = %v", err)
	}
	if err := svc.enqueueAutomaticClipRecommendationJob(ctx, ClipEnqueueInput{ChannelID: "channel"}); err != nil {
		t.Fatalf("swallowed config error = %v", err)
	}
}
