package activity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type fakeStreamStore struct {
	state                *StreamProjectionState
	claimErr             error
	claimCalls           int
	pending              []string
	pendingLimit         int
	pendingCalls         int
	saveOK               bool
	savedStateID         string
	savedOwner           string
	savedSeq             int64
	savedIDs             []string
	saveCalls            int
	rows                 []ActivityRow
	findIDs              []string
	distinctDocs         []StreamDistinctDoc
	distinctErr          error
	distinctInsertedIDs  []string
	distinctLookupIDs    []string
	distinctLookupSeq    int64
	ops                  []StreamAggregateOp
	opsErr               error
	marked               []string
	completeOK           bool
	completeCalls        int
	completeStateID      string
	completeOwner        string
	releaseCalls         int
	releaseStateID       string
	releaseOwner         string
	releaseEpoch         time.Time
	owned                bool
	ownedCalls           int
	renewCalls           int
	oldest               *time.Time
	healthState          *StreamHealthState
	captureSession       *CaptureSession
	captureLookupChannel string
	captureLookupAt      time.Time
	inserted             []StreamActivityDoc
	insertErr            error
	summary              *StreamAggregateRow
	ranks                map[string][]StreamAggregateRow
	chart                []StreamAggregateRow
	pendingExists        bool
}

func newFakeStreamStore() *fakeStreamStore {
	return &fakeStreamStore{
		state:      &StreamProjectionState{ID: StreamStateID, Seq: 0},
		saveOK:     true,
		completeOK: true,
		owned:      true,
		ranks:      make(map[string][]StreamAggregateRow),
	}
}

func (f *fakeStreamStore) EnsureStreamState(ctx context.Context) error { return nil }
func (f *fakeStreamStore) ClaimStreamState(ctx context.Context, owner string, now, leaseUntil time.Time) (*StreamProjectionState, error) {
	f.claimCalls++
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	return f.state, nil
}
func (f *fakeStreamStore) RenewStreamLease(ctx context.Context, stateID, owner string, leaseUntil time.Time) (bool, error) {
	f.renewCalls++
	return true, nil
}
func (f *fakeStreamStore) StreamStateOwned(ctx context.Context, stateID, owner string, after time.Time) (bool, error) {
	f.ownedCalls++
	return f.owned, nil
}
func (f *fakeStreamStore) FindPendingStreamActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	f.pendingCalls++
	f.pendingLimit = limit
	return f.pending, nil
}
func (f *fakeStreamStore) SaveStreamActive(ctx context.Context, stateID, owner string, seq int64, ids []string) (bool, error) {
	f.saveCalls++
	f.savedStateID = stateID
	f.savedOwner = owner
	f.savedSeq = seq
	f.savedIDs = append([]string(nil), ids...)
	return f.saveOK, nil
}
func (f *fakeStreamStore) FindStreamActivities(ctx context.Context, ids []string) ([]ActivityRow, error) {
	f.findIDs = append([]string(nil), ids...)
	return f.rows, nil
}
func (f *fakeStreamStore) BulkInsertDistinct(ctx context.Context, docs []StreamDistinctDoc) error {
	f.distinctDocs = append([]StreamDistinctDoc(nil), docs...)
	return f.distinctErr
}
func (f *fakeStreamStore) FindDistinctInsertedIDs(ctx context.Context, ids []string, seq int64) ([]string, error) {
	f.distinctLookupIDs = append([]string(nil), ids...)
	f.distinctLookupSeq = seq
	if f.distinctInsertedIDs != nil {
		return f.distinctInsertedIDs, nil
	}
	return append([]string(nil), ids...), nil
}
func (f *fakeStreamStore) BulkUpsertStreamAggregates(ctx context.Context, ops []StreamAggregateOp) error {
	f.ops = append([]StreamAggregateOp(nil), ops...)
	return f.opsErr
}
func (f *fakeStreamStore) MarkStreamActivitiesProcessed(ctx context.Context, ids []string) error {
	f.marked = append([]string(nil), ids...)
	return nil
}
func (f *fakeStreamStore) CompleteStreamProjection(ctx context.Context, stateID, owner string, updatedAt time.Time) (bool, error) {
	f.completeCalls++
	f.completeStateID = stateID
	f.completeOwner = owner
	return f.completeOK, nil
}
func (f *fakeStreamStore) ReleaseStreamState(ctx context.Context, stateID, owner string, epoch time.Time) error {
	f.releaseCalls++
	f.releaseStateID = stateID
	f.releaseOwner = owner
	f.releaseEpoch = epoch
	return nil
}
func (f *fakeStreamStore) OldestPendingActivity(ctx context.Context, now time.Time) (*time.Time, error) {
	return f.oldest, nil
}
func (f *fakeStreamStore) StreamStateForHealth(ctx context.Context) (*StreamHealthState, error) {
	return f.healthState, nil
}
func (f *fakeStreamStore) FindCaptureSession(ctx context.Context, channelID string, at time.Time) (*CaptureSession, error) {
	f.captureLookupChannel = channelID
	f.captureLookupAt = at
	return f.captureSession, nil
}
func (f *fakeStreamStore) InsertStreamActivity(ctx context.Context, doc StreamActivityDoc) error {
	f.inserted = append(f.inserted, doc)
	return f.insertErr
}
func (f *fakeStreamStore) FindStreamSummaryAggregate(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) (*StreamAggregateRow, error) {
	return f.summary, nil
}
func (f *fakeStreamStore) FindStreamRankAggregates(ctx context.Context, channelID string, sessionID bson.ObjectID, kind string, now time.Time, limit int64) ([]StreamAggregateRow, error) {
	return f.ranks[kind], nil
}
func (f *fakeStreamStore) FindStreamChartAggregates(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) ([]StreamAggregateRow, error) {
	return f.chart, nil
}
func (f *fakeStreamStore) StreamActivityPendingExists(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) (bool, error) {
	return f.pendingExists, nil
}

func TestExtractTimelineEmotes(t *testing.T) {
	fragments := []ChatFragment{
		{Type: "text", Text: "ignored"},
		{Type: "emote", Text: "Kappa", Emote: &ChatFragmentEmote{ID: "25"}},
		{Type: "emote", Text: "Kappa", Emote: &ChatFragmentEmote{ID: "25"}},
		{Type: "emote", Text: "Nobody", Emote: &ChatFragmentEmote{ID: ""}},
		{Type: "emote", Text: strings.Repeat("ñ", 70), Emote: &ChatFragmentEmote{ID: "long_emote"}},
	}
	rows := ExtractTimelineEmotes(ChatMessage{Fragments: fragments})
	if len(rows) != 2 {
		t.Fatalf("emotes = %+v", rows)
	}
	if rows[0].Key != "twitch:25" || rows[0].Label != "Kappa" || rows[0].Count != 2 {
		t.Fatalf("first emote = %+v", rows[0])
	}
	if len([]rune(rows[1].Label)) != 64 || rows[1].Count != 1 {
		t.Fatalf("long emote = %+v", rows[1])
	}

	capped := make([]ChatFragment, 0, 501)
	for i := 0; i < 501; i++ {
		capped = append(capped, ChatFragment{Type: "emote", Text: "Kappa", Emote: &ChatFragmentEmote{ID: "25"}})
	}
	if got := ExtractTimelineEmotes(ChatMessage{Fragments: capped}); len(got) != 1 || got[0].Count != 500 {
		t.Fatalf("500 fragment cap = %+v", got)
	}
	if empty := ExtractTimelineEmotes(ChatMessage{}); empty == nil || len(empty) != 0 {
		t.Fatalf("empty emotes = %#v", empty)
	}
}

func TestCaptureStreamActivity(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	store := newFakeStreamStore()
	sessionID := bson.NewObjectID()
	session := &CaptureSession{ID: sessionID, StartedAt: now.Add(-time.Hour)}
	occurred := now.Add(-10 * time.Minute)
	value := 4.0
	input := CaptureInput{
		ChannelID:  "123",
		EventID:    "e1",
		Kind:       "message",
		OccurredAt: &occurred,
		Session:    session,
		Actor:      strings.Repeat("ñ", 70),
		ActorLabel: strings.Repeat("😀", 70),
		Key:        strings.Repeat("k", 120),
		Label:      strings.Repeat("l", 120),
		Value:      &value,
		Outcome:    "error",
		Emotes:     []ActivityEmote{{Key: "twitch:25", Label: "Kappa", Count: 2}},
	}
	if err := CaptureStreamActivity(context.Background(), store, clock, input); err != nil {
		t.Fatal(err)
	}
	if len(store.inserted) != 1 {
		t.Fatalf("inserted = %d", len(store.inserted))
	}
	item := store.inserted[0]
	if item.ID != HashParts("123", "message", "e1") || item.SessionID != sessionID {
		t.Fatalf("doc identity = %+v", item)
	}
	if item.Offset != 3000 || item.Value != 4 || item.Outcome != "error" {
		t.Fatalf("doc values = %+v", item)
	}
	if len([]rune(item.Actor)) != 64 || len([]rune(item.ActorLabel)) != 64 || len([]rune(item.Key)) != 100 || len([]rune(item.Label)) != 100 {
		t.Fatalf("doc bounds = actor %d label %d key %d label %d", len([]rune(item.Actor)), len([]rune(item.ActorLabel)), len([]rune(item.Key)), len([]rune(item.Label)))
	}
	if !item.ExpiresAt.Equal(time.UnixMilli(occurred.UnixMilli() + RetentionMs)) {
		t.Fatalf("expiresAt = %v", item.ExpiresAt)
	}

	// Out of retention and future timestamps are ignored without writes.
	old := now.Add(-91 * 24 * time.Hour)
	future := now.Add(61 * time.Second)
	if err := CaptureStreamActivity(context.Background(), store, clock, CaptureInput{ChannelID: "123", EventID: "old", Kind: "follow", OccurredAt: &old, Session: session}); err != nil {
		t.Fatal(err)
	}
	if err := CaptureStreamActivity(context.Background(), store, clock, CaptureInput{ChannelID: "123", EventID: "future", Kind: "follow", OccurredAt: &future, Session: session}); err != nil {
		t.Fatal(err)
	}
	if err := CaptureStreamActivity(context.Background(), store, clock, CaptureInput{ChannelID: "", EventID: "x", Kind: "follow"}); err != nil {
		t.Fatal(err)
	}
	if len(store.inserted) != 1 {
		t.Fatalf("ignored captures inserted = %d", len(store.inserted))
	}

	// Session lookup path and session start boundary.
	store = newFakeStreamStore()
	store.captureSession = session
	if err := CaptureStreamActivity(context.Background(), store, clock, CaptureInput{ChannelID: "123", EventID: "e2", Kind: "follow"}); err != nil {
		t.Fatal(err)
	}
	if len(store.inserted) != 1 || store.captureLookupChannel != "123" || !store.captureLookupAt.Equal(now) {
		t.Fatalf("lookup capture = %+v lookup=%s %v", store.inserted, store.captureLookupChannel, store.captureLookupAt)
	}
	if store.inserted[0].Offset != 3600 || store.inserted[0].Value != 1 || store.inserted[0].Outcome != "ok" {
		t.Fatalf("lookup defaults = %+v", store.inserted[0])
	}
	store = newFakeStreamStore()
	beforeStart := now.Add(-2 * time.Hour)
	if err := CaptureStreamActivity(context.Background(), store, clock, CaptureInput{ChannelID: "123", EventID: "e3", Kind: "follow", OccurredAt: &beforeStart, Session: session}); err != nil {
		t.Fatal(err)
	}
	if len(store.inserted) != 0 {
		t.Fatal("event before session start must be ignored")
	}
	store = newFakeStreamStore()
	store.captureSession = nil
	if err := CaptureStreamActivity(context.Background(), store, clock, CaptureInput{ChannelID: "123", EventID: "e4", Kind: "follow"}); err != nil {
		t.Fatal(err)
	}
	if len(store.inserted) != 0 {
		t.Fatal("missing session must be ignored")
	}

	store = newFakeStreamStore()
	store.insertErr = &mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000}}}
	if err := CaptureStreamActivity(context.Background(), store, clock, input); err != nil {
		t.Fatalf("duplicate capture must be ignored: %v", err)
	}
	store = newFakeStreamStore()
	boom := errors.New("boom")
	store.insertErr = boom
	if err := CaptureStreamActivity(context.Background(), store, clock, input); !errors.Is(err, boom) {
		t.Fatalf("insert error = %v", err)
	}
}

func findOp(ops []StreamAggregateOp, scope, kind, key, actor string, bucket int64) *StreamAggregateOp {
	for i := range ops {
		op := &ops[i]
		if op.Scope == scope && op.Kind == kind && op.Key == key && op.Actor == actor && op.Bucket == bucket {
			return op
		}
	}
	return nil
}

func TestProjectStreamActivityBatchBuildsAggregates(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	store := newFakeStreamStore()
	store.state = &StreamProjectionState{ID: StreamStateID, Seq: 2}
	store.pending = []string{"1", "2", "3", "4", "5", "6"}
	sessionID := bson.NewObjectID()
	base := time.Date(2026, 10, 19, 11, 0, 0, 0, time.UTC)
	exp := base.Add(24 * time.Hour)
	store.rows = []ActivityRow{
		{ID: "1", ChannelID: "c1", SessionID: sessionID, OccurredAt: base, ExpiresAt: exp, Kind: "message", Actor: "viewer-a", Offset: 10, Emotes: []ActivityEmote{{Key: "twitch:25", Label: "Kappa", Count: 2}}},
		{ID: "2", ChannelID: "c1", SessionID: sessionID, OccurredAt: base.Add(time.Second), ExpiresAt: exp.Add(time.Hour), Kind: "message", Actor: "viewer-b", Offset: 10},
		{ID: "3", ChannelID: "c1", SessionID: sessionID, OccurredAt: base.Add(2 * time.Second), ExpiresAt: exp.Add(2 * time.Hour), Kind: "message", Actor: "viewer-a", Offset: 10},
		{ID: "4", ChannelID: "c1", SessionID: sessionID, OccurredAt: base.Add(3 * time.Second), ExpiresAt: exp, Kind: "message", Actor: BotAccountID, Offset: 10},
		{ID: "5", ChannelID: "c1", SessionID: sessionID, OccurredAt: base.Add(4 * time.Second), ExpiresAt: exp, Kind: "command", Actor: "viewer-b", Offset: 310, Key: "hello", Label: "!hello", Outcome: "error"},
		{ID: "6", ChannelID: "c1", SessionID: sessionID, OccurredAt: base.Add(5 * time.Second), ExpiresAt: exp, Kind: "follow", Actor: "viewer-c", Offset: 310, Value: 3, HasValue: true},
	}
	count, err := ProjectStreamActivityBatch(context.Background(), store, clock, 5000, func() string { return "owner" })
	if err != nil {
		t.Fatal(err)
	}
	if count != 6 {
		t.Fatalf("count = %d, want 6", count)
	}
	if store.pendingLimit != 1000 {
		t.Fatalf("limit clamp = %d, want 1000", store.pendingLimit)
	}
	if store.savedSeq != 3 || len(store.savedIDs) != 6 {
		t.Fatalf("saved active = %d %v", store.savedSeq, store.savedIDs)
	}
	if len(store.distinctDocs) != 2 {
		t.Fatalf("distinct docs = %+v", store.distinctDocs)
	}
	for _, doc := range store.distinctDocs {
		if doc.Bucket != 0 || doc.FirstSeq != 3 || doc.SessionID != sessionID || doc.ID != HashParts("c1", sessionID.Hex(), "distinct", doc.Actor, int64(0)) {
			t.Fatalf("distinct doc = %+v", doc)
		}
	}
	summary := findOp(store.ops, "summary", "", "", "", -1)
	if summary == nil || summary.Inc["messages"] != 4 || summary.Inc["emotes"] != 2 || summary.Inc["emoteMessages"] != 1 || summary.Inc["commands"] != 1 || summary.Inc["follows"] != 3 {
		t.Fatalf("summary op = %+v", summary)
	}
	if summary.Seq != 3 || summary.SessionID != sessionID || !summary.FirstAt.Equal(base) || !summary.ExpiresAt.Equal(exp.Add(2*time.Hour)) {
		t.Fatalf("summary fence = %+v", summary)
	}
	if summary.MessageAt == nil || !summary.MessageAt.Equal(base) {
		t.Fatalf("summary messageAt = %v", summary.MessageAt)
	}
	chart0 := findOp(store.ops, "chart", "", "", "", 0)
	if chart0 == nil || chart0.Inc["messages"] != 4 || chart0.Inc["emotes"] != 2 || chart0.Inc["chatters"] != 2 || chart0.Inc["emoteMessages"] != 1 {
		t.Fatalf("chart0 op = %+v", chart0)
	}
	chart1 := findOp(store.ops, "chart", "", "", "", 1)
	if chart1 == nil || chart1.Inc["commands"] != 1 || chart1.Inc["follows"] != 3 {
		t.Fatalf("chart1 op = %+v", chart1)
	}
	rankCommand := findOp(store.ops, "rank", "command", "hello", "", -1)
	if rankCommand == nil || rankCommand.Inc["count"] != 1 || rankCommand.Inc["failures"] != 1 || rankCommand.Label != "!hello" {
		t.Fatalf("rank command = %+v", rankCommand)
	}
	actorCommand := findOp(store.ops, "actor", "command", "hello", "viewer-b", -1)
	if actorCommand == nil || actorCommand.Label != "viewer-b" || actorCommand.Inc["failures"] != 1 {
		t.Fatalf("actor command = %+v", actorCommand)
	}
	rankEmote := findOp(store.ops, "rank", "emote", "twitch:25", "", -1)
	if rankEmote == nil || rankEmote.Inc["count"] != 2 || rankEmote.Inc["messages"] != 1 || rankEmote.Label != "Kappa" {
		t.Fatalf("rank emote = %+v", rankEmote)
	}
	actorEmote := findOp(store.ops, "actor", "emote", "twitch:25", "viewer-a", -1)
	if actorEmote == nil || actorEmote.Label != "viewer-a" || actorEmote.Inc["count"] != 2 {
		t.Fatalf("actor emote = %+v", actorEmote)
	}
	if store.completeCalls != 1 || store.releaseCalls != 1 || store.releaseStateID != StreamStateID || store.releaseOwner != "owner" || !store.releaseEpoch.Equal(Epoch()) {
		t.Fatalf("completion/release = %d/%d %s %s %v", store.completeCalls, store.releaseCalls, store.releaseStateID, store.releaseOwner, store.releaseEpoch)
	}
	if len(store.marked) != 6 {
		t.Fatalf("marked = %v", store.marked)
	}
}

func TestProjectStreamActivityBatchReplayLeaseAndErrors(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	sessionID := bson.NewObjectID()
	base := time.Date(2026, 10, 19, 11, 0, 0, 0, time.UTC)
	row := ActivityRow{ID: "x", ChannelID: "c1", SessionID: sessionID, OccurredAt: base, ExpiresAt: base.Add(time.Hour), Kind: "command", Actor: "viewer", Key: "hi", Label: "!hi"}

	replay := newFakeStreamStore()
	replay.state = &StreamProjectionState{ID: StreamStateID, Seq: 4, ActiveSeq: 5, ActiveIDs: []string{"x"}}
	replay.rows = []ActivityRow{row}
	count, err := ProjectStreamActivityBatch(context.Background(), replay, clock, 0, func() string { return "owner" })
	if err != nil || count != 1 {
		t.Fatalf("replay = %d %v", count, err)
	}
	if replay.pendingCalls != 0 || replay.saveCalls != 0 {
		t.Fatal("persisted batch must not select or save new active ids")
	}
	if len(replay.ops) == 0 || replay.ops[0].Seq != 5 {
		t.Fatalf("replay seq ops = %+v", replay.ops)
	}
	if replay.pendingLimit != 0 {
		t.Fatal("pending lookup should not run for replay")
	}

	// clamp low on an empty pending pass
	empty := newFakeStreamStore()
	if count, err := ProjectStreamActivityBatch(context.Background(), empty, clock, 0, nil); err != nil || count != 0 {
		t.Fatalf("empty = %d %v", count, err)
	}
	if empty.pendingLimit != 1 || empty.releaseCalls != 1 || empty.completeCalls != 0 {
		t.Fatalf("empty accounting = limit %d release %d complete %d", empty.pendingLimit, empty.releaseCalls, empty.completeCalls)
	}

	lost := newFakeStreamStore()
	lost.saveOK = false
	lost.pending = []string{"x"}
	if _, err := ProjectStreamActivityBatch(context.Background(), lost, clock, 500, func() string { return "owner" }); !errors.Is(err, ErrStreamActivityLeaseLost) {
		t.Fatalf("save lease loss = %v", err)
	}
	if lost.releaseCalls != 1 {
		t.Fatal("release after save lease loss")
	}

	dup := newFakeStreamStore()
	dup.pending = []string{"x"}
	dup.rows = []ActivityRow{row}
	dup.opsErr = &mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Code: 11000}}}}
	if _, err := ProjectStreamActivityBatch(context.Background(), dup, clock, 500, func() string { return "owner" }); err != nil {
		t.Fatalf("all duplicate ops must be ignored: %v", err)
	}
	dup = newFakeStreamStore()
	dup.pending = []string{"x"}
	dup.rows = []ActivityRow{row}
	dup.opsErr = &mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Code: 121}}}}
	if _, err := ProjectStreamActivityBatch(context.Background(), dup, clock, 500, func() string { return "owner" }); err == nil {
		t.Fatal("non-duplicate ops error must propagate")
	}
	if dup.releaseCalls != 1 {
		t.Fatal("release after ops error")
	}
}

func TestStreamActivityHealth(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	oldest := now.Add(-2 * time.Minute)
	seq := int64(123)
	store := newFakeStreamStore()
	store.oldest = &oldest
	store.healthState = &StreamHealthState{Exists: true, Seq: &seq, ActiveCount: 8}
	values, err := StreamActivityHealth(context.Background(), store, clock)
	if err != nil {
		t.Fatal(err)
	}
	if !mapBoolValue(values, "pending_work") || mapIntValue(values, "oldest_pending_age_ms") != 120000 ||
		mapIntValue(values, "checkpoint_seq") != 123 || mapIntValue(values, "active_batch_events") != 8 {
		t.Fatalf("health = %#v", values)
	}

	empty := newFakeStreamStore()
	values, err = StreamActivityHealth(context.Background(), empty, clock)
	if err != nil {
		t.Fatal(err)
	}
	if mapBoolValue(values, "pending_work") || values["oldest_pending_age_ms"] != nil || values["checkpoint_seq"] != nil || values["active_batch_events"] != nil {
		t.Fatalf("empty health = %#v", values)
	}

	zeroSeq := newFakeStreamStore()
	zero := int64(0)
	zeroSeq.healthState = &StreamHealthState{Exists: true, Seq: &zero, ActiveCount: 0}
	values, err = StreamActivityHealth(context.Background(), zeroSeq, clock)
	if err != nil {
		t.Fatal(err)
	}
	if values["checkpoint_seq"] == nil || mapIntValue(values, "checkpoint_seq") != 0 || values["active_batch_events"] == nil || mapIntValue(values, "active_batch_events") != 0 {
		t.Fatalf("zero health = %#v", values)
	}
}

func TestGetStreamActivityTierProjection(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	sessionID := bson.NewObjectID()
	started := now.Add(-time.Hour)
	firstAt := started
	messageAt := started.Add(time.Minute)
	updatedAt := started.Add(2 * time.Minute)
	store := newFakeStreamStore()
	store.summary = &StreamAggregateRow{
		Messages: 10, Commands: 2, Emotes: 3, EmoteMessages: 1,
		Redemptions: 1, Follows: 4, Subs: 2, Bits: 100, Raids: 1,
		FirstAt: &firstAt, MessageStartedAt: &messageAt, UpdatedAt: &updatedAt,
	}
	store.ranks["command"] = []StreamAggregateRow{{Key: "hello", Label: "!hello", Count: 2, Failures: 1}}
	store.ranks["emote"] = []StreamAggregateRow{{Key: "twitch:25", Label: "Kappa", Count: 3, Messages: 1}}
	series := make([]StreamAggregateRow, 0, 2001)
	for i := 0; i < 2001; i++ {
		series = append(series, StreamAggregateRow{Bucket: int64(i), Messages: float64(i), Chatters: 1, Commands: 2, Emotes: 3})
	}
	store.chart = series
	store.pendingExists = true

	free, err := GetStreamActivity(context.Background(), store, clock, "c1", sessionID, "free")
	if err != nil {
		t.Fatal(err)
	}
	if !mapBoolValue(free, "truncated") {
		t.Fatal("2001 chart rows must mark truncated")
	}
	totals := free["totals"].(map[string]any)
	if mapIntValue(totals, "messages") != 10 || mapIntValue(totals, "commands") != 2 || mapIntValue(totals, "bits") != 100 || mapIntValue(totals, "raids") != 1 {
		t.Fatalf("totals = %+v", totals)
	}
	commands := free["commands"].([]any)
	command := commands[0].(map[string]any)
	if _, exists := command["errors"]; exists {
		t.Fatal("free command rows must omit errors")
	}
	chart := free["series"].([]any)
	if len(chart) != 2000 {
		t.Fatalf("series len = %d", len(chart))
	}
	firstSeries := chart[0].(map[string]any)
	if _, exists := firstSeries["commands"]; exists {
		t.Fatal("free series rows must omit commands")
	}
	if _, exists := firstSeries["emotes"]; exists {
		t.Fatal("free series rows must omit emotes")
	}
	if mapFloatValue(firstSeries, "offsetSeconds") != 0 {
		t.Fatalf("offsetSeconds = %#v", firstSeries["offsetSeconds"])
	}
	capabilities := free["capabilities"].(map[string]any)
	if mapBoolValue(capabilities, "trends") || mapBoolValue(capabilities, "comparison") || mapBoolValue(capabilities, "users") {
		t.Fatalf("free capabilities = %+v", capabilities)
	}
	if !mapBoolValue(free, "pending") || free["planTier"] != "free" {
		t.Fatalf("free flags = %#v", free)
	}
	if got := free["coverageStartedAt"].(time.Time); !got.Equal(firstAt) {
		t.Fatalf("coverageStartedAt = %v", got)
	}
	if got := free["chatterStartedAt"].(time.Time); !got.Equal(messageAt) {
		t.Fatalf("chatterStartedAt = %v", got)
	}
	if got := free["updatedAt"].(time.Time); !got.Equal(updatedAt) {
		t.Fatalf("updatedAt = %v", got)
	}

	pro, err := GetStreamActivity(context.Background(), store, clock, "c1", sessionID, "pro")
	if err != nil {
		t.Fatal(err)
	}
	proCommand := pro["commands"].([]any)[0].(map[string]any)
	if mapIntValue(proCommand, "errors") != 1 {
		t.Fatalf("pro errors = %#v", proCommand)
	}
	proSeries := pro["series"].([]any)[1].(map[string]any)
	if mapFloatValue(proSeries, "commands") != 2 || mapFloatValue(proSeries, "emotes") != 3 || mapFloatValue(proSeries, "offsetSeconds") != 300 {
		t.Fatalf("pro series = %+v", proSeries)
	}
	proCaps := pro["capabilities"].(map[string]any)
	if !mapBoolValue(proCaps, "trends") || !mapBoolValue(proCaps, "comparison") || !mapBoolValue(proCaps, "users") {
		t.Fatalf("pro capabilities = %+v", proCaps)
	}

	store.summary = nil
	store.ranks["command"] = nil
	store.ranks["emote"] = nil
	store.chart = nil
	store.pendingExists = false
	empty, err := GetStreamActivity(context.Background(), store, clock, "c1", sessionID, "premium")
	if err != nil {
		t.Fatal(err)
	}
	if empty["totals"] != nil || empty["coverageStartedAt"] != nil || empty["chatterStartedAt"] != nil || empty["updatedAt"] != nil {
		t.Fatalf("empty activity = %#v", empty)
	}
	if mapBoolValue(empty, "truncated") {
		t.Fatal("empty chart must not be truncated")
	}
}
