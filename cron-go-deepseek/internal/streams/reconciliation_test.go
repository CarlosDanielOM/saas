package streams

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type fakeTwitch struct {
	fn    func(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error)
	calls []url.Values
}

func (f *fakeTwitch) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	copyQuery := url.Values{}
	for key, values := range query {
		copyQuery[key] = append([]string(nil), values...)
	}
	f.calls = append(f.calls, copyQuery)
	if f.fn != nil {
		return f.fn(ctx, auth, method, path, query, body)
	}
	return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[]}`)}, nil
}

func TestFetchLiveStreamsProviderErrorsBatchesAndUTF8(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	logger := &fakeLogger{}
	responses := []func() (platform.HelixResponse, error){
		func() (platform.HelixResponse, error) { return platform.HelixResponse{Status: 503}, nil },
		func() (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[],"pagination":{"cursor":"next"}}`)}, nil
		},
		func() (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"user_id":"other","id":"x"}]}`)}, nil
		},
		func() (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[],"pagination":{}}`)}, nil
		},
		func() (platform.HelixResponse, error) { return platform.HelixResponse{}, errors.New("network down") },
		func() (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"s-🎬","user_id":"ch1","user_login":"streamer_日本","user_name":"配信者🎬","title":"題名🎬","game_name":"ゲーム🎬","viewer_count":19,"started_at":"2026-09-05T11:00:00Z"}],"pagination":{}}`)}, nil
		},
	}
	idx := 0
	twitch := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		call := responses[idx]
		idx++
		return call()
	}}
	store := &fakeStore{}
	svc := newTestService(store, nil, nil, logger, clock)
	svc.deps.Twitch = twitch

	checked := map[string]bool{}
	if got := svc.FetchLiveStreamsByChannelIDs(ctx, []string{"ch1", "ch1", ""}, checked); len(got) != 0 || checked["ch1"] {
		t.Fatalf("503 response produced evidence: map=%v checked=%v", got, checked)
	}
	if got := svc.FetchLiveStreamsByChannelIDs(ctx, []string{"ch1"}, checked); len(got) != 0 || checked["ch1"] {
		t.Fatalf("cursor response produced evidence: checked=%v", checked)
	}
	if got := svc.FetchLiveStreamsByChannelIDs(ctx, []string{"ch1"}, checked); len(got) != 0 || checked["ch1"] {
		t.Fatalf("foreign user stream produced evidence: checked=%v", checked)
	}
	svc.FetchLiveStreamsByChannelIDs(ctx, []string{"ch1"}, checked)
	if !checked["ch1"] {
		t.Fatal("complete successful batch must mark checked")
	}
	checked2 := map[string]bool{}
	svc.FetchLiveStreamsByChannelIDs(ctx, []string{"ch1"}, checked2)
	if checked2["ch1"] {
		t.Fatal("transport error must not mark checked")
	}
	checked3 := map[string]bool{}
	streams := svc.FetchLiveStreamsByChannelIDs(ctx, []string{"ch1"}, checked3)
	stream, ok := streams["ch1"]
	if !ok || stream.ID != "s-🎬" || stream.Title != "題名🎬" || stream.UserLogin != "streamer_日本" || stream.ViewerCount != 19 {
		t.Fatalf("utf8 stream = %+v", stream)
	}
	if !checked3["ch1"] {
		t.Fatal("successful multibyte batch must be marked checked")
	}
	// Provider failure and success are logged as required.
	seenWarn, seenError := false, false
	for _, record := range logger.records {
		if record.level == platform.LogLevelWarn && record.message == "Helix streams request returned non-OK response" {
			seenWarn = true
			if record.fields["status"] != 503 {
				t.Fatalf("warn status field = %v", record.fields["status"])
			}
		}
		if record.level == platform.LogLevelError && record.message == "Failed fetching live streams from Helix" {
			seenError = true
		}
	}
	if !seenWarn || !seenError {
		t.Fatalf("provider logs missing warn=%v error=%v", seenWarn, seenError)
	}

	// 101 IDs split into 100 + 1 batches.
	ids := make([]string, 0, 101)
	for i := 0; i < 101; i++ {
		ids = append(ids, "id-"+strings.Repeat("🎬", 1)+"-"+time.Duration(i).String())
	}
	callsBefore := len(twitch.calls)
	twitch.fn = func(_ context.Context, _ platform.TwitchAuth, _ string, _ string, query url.Values, _ any) (platform.HelixResponse, error) {
		if len(query["user_id"]) > 100 {
			t.Fatalf("batch larger than 100: %d", len(query["user_id"]))
		}
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[],"pagination":{}}`)}, nil
	}
	svc.FetchLiveStreamsByChannelIDs(ctx, ids, nil)
	if got := len(twitch.calls) - callsBefore; got != 2 {
		t.Fatalf("batch calls = %d, want 2", got)
	}
}

func TestCollectSnapshotsMultibyteAndOfflineClosure(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	logger := &fakeLogger{}
	sessionLive := Session{
		ID: bson.NewObjectID(), ChannelID: "ch1", StreamID: "s1",
		StartedAt: clock.now.Add(-time.Hour), Status: "live", SampleCount: 2, SampleTotalViewers: 30, PeakViewers: 20,
		Messages: 4, Commands: 1,
	}
	sessionOffline := Session{
		ID: bson.NewObjectID(), ChannelID: "ch2", StreamID: "s2",
		StartedAt: clock.now.Add(-time.Hour), Status: "live",
	}
	store := &fakeStore{}
	var cutoff time.Time
	store.deleteSnapshotsBeforeFn = func(_ context.Context, at time.Time) error {
		cutoff = at
		return nil
	}
	store.findActiveLiveSessionsFn = func(context.Context) ([]Session, error) {
		return []Session{sessionLive, sessionOffline}, nil
	}
	var snapshot ViewerSnapshot
	store.createViewerSnapshotFn = func(_ context.Context, input ViewerSnapshot) error {
		snapshot = input
		return nil
	}
	var sampleUpdate SampleUpdate
	store.updateLiveSessionSampleFn = func(_ context.Context, input SampleUpdate) (bool, error) {
		sampleUpdate = input
		return true, nil
	}
	store.incrementOfflineChecksFn = func(_ context.Context, session *Session) (*Session, error) {
		updated := *session
		updated.ConsecutiveOfflineChecks = 2
		return &updated, nil
	}
	var closedSession *Session
	store.closeSnapshotSessionFn = func(_ context.Context, updated *Session, now time.Time) (bool, error) {
		closedSession = updated
		return true, nil
	}
	store.findClipConfigFn = func(context.Context, string) (*ClipRecommendationConfig, error) {
		return &ClipRecommendationConfig{AutoAnalyzeEnabled: false}, nil
	}
	twitch := &fakeTwitch{fn: func(_ context.Context, _ platform.TwitchAuth, _ string, _ string, query url.Values, _ any) (platform.HelixResponse, error) {
		// Return live data only for ch1; absence is complete evidence for ch2 too.
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"s1","user_id":"ch1","user_login":"streamer🎬","title":"タイトル🎬","game_name":"ゲーム","viewer_count":25,"started_at":"2026-09-05T11:00:00Z"}],"pagination":{}}`)}, nil
	}}
	growth := &fakeGrowth{}
	queues := &fakeQueues{}
	svc := newTestService(store, queues, growth, logger, clock)
	svc.deps.Twitch = twitch
	events := svc.CollectLiveViewerSnapshots(ctx)
	if events != 2 {
		t.Fatalf("snapshot events = %d, want 2", events)
	}
	wantCutoff := clock.now.Add(-time.Duration(SnapshotRetentionDays) * 24 * time.Hour)
	if cutoff != wantCutoff {
		t.Fatalf("retention cutoff = %v, want %v", cutoff, wantCutoff)
	}
	if snapshot.ChannelID != "ch1" || snapshot.Title != "タイトル🎬" || snapshot.Viewers != 25 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if sampleUpdate.SampleCount != 3 || sampleUpdate.SampleTotal != 55 || sampleUpdate.Average != 18 || sampleUpdate.Peak != 25 {
		t.Fatalf("sample update = %+v", sampleUpdate)
	}
	if len(growth.confirmed) != 1 || growth.confirmed[0] != "ch1" {
		t.Fatalf("confirmed = %v", growth.confirmed)
	}
	if closedSession == nil || closedSession.ChannelID != "ch2" || len(growth.ended) != 1 || growth.ended[0] != "ch2" {
		t.Fatalf("closed=%+v ended=%v", closedSession, growth.ended)
	}
	if len(queues.summaryInputs) != 1 || queues.summaryInputs[0].Reason != "orphaned_session_reconciliation" || queues.summaryInputs[0].PropagateErrors {
		t.Fatalf("summary inputs = %+v", queues.summaryInputs)
	}
	_ = logger
}

func TestCollectSnapshotsIncompleteListAndIsolatedFailures(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	sessions := []Session{
		{ID: bson.NewObjectID(), ChannelID: "ch1", StreamID: "s1", StartedAt: clock.now.Add(-time.Hour), Status: "live"},
		{ID: bson.NewObjectID(), ChannelID: "ch2", StreamID: "s2", StartedAt: clock.now.Add(-time.Hour), Status: "live"},
	}
	store := &fakeStore{}
	store.findActiveLiveSessionsFn = func(context.Context) ([]Session, error) { return sessions, nil }
	offlineCalls := 0
	store.incrementOfflineChecksFn = func(_ context.Context, session *Session) (*Session, error) {
		offlineCalls++
		return nil, nil
	}
	twitch := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 503}, nil
	}}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	svc.deps.Twitch = twitch
	svc.CollectLiveViewerSnapshots(ctx)
	if offlineCalls != 0 {
		t.Fatalf("incomplete list incremented offline checks %d times", offlineCalls)
	}

	// One failed snapshot insert does not skip the other session.
	sampleCalls := 0
	store.createViewerSnapshotFn = func(_ context.Context, input ViewerSnapshot) error {
		if input.ChannelID == "ch1" {
			return errors.New("one failed sample")
		}
		return nil
	}
	store.updateLiveSessionSampleFn = func(_ context.Context, input SampleUpdate) (bool, error) {
		sampleCalls++
		if input.SessionID != sessions[1].ID {
			t.Fatalf("unexpected sample update for %s", input.SessionID.Hex())
		}
		return true, nil
	}
	twitch.fn = func(_ context.Context, _ platform.TwitchAuth, _ string, _ string, _ url.Values, _ any) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[
                    {"id":"s1","user_id":"ch1","viewer_count":10},
                    {"id":"s2","user_id":"ch2","viewer_count":20}
                ],"pagination":{}}`)}, nil
	}
	svc.CollectLiveViewerSnapshots(ctx)
	if sampleCalls != 1 {
		t.Fatalf("second session samples = %d, want 1", sampleCalls)
	}

	// Retention deletion error aborts before sampling and logs the outer failure.
	logger := &fakeLogger{}
	storeErr := &fakeStore{}
	storeErr.deleteSnapshotsBeforeFn = func(context.Context, time.Time) error { return errors.New("mongo delete failed") }
	storeErr.findActiveLiveSessionsFn = func(context.Context) ([]Session, error) {
		t.Fatal("sampling must not run after retention delete failure")
		return nil, nil
	}
	svcErr := newTestService(storeErr, nil, nil, logger, clock)
	svcErr.CollectLiveViewerSnapshots(ctx)
	if len(logger.records) == 0 || logger.records[0].message != "Failed collecting live viewer snapshots" {
		t.Fatalf("outer failure log = %+v", logger.records)
	}
}

func TestReconcileCachedBoardFreshnessAndErrors(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	fresh := clock.now.Add(-20 * time.Second).UTC().Format(time.RFC3339Nano)
	stale := clock.now.Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano)
	store := &fakeStore{}
	store.readCachedLiveBoardFn = func(context.Context) ([]LiveChannel, error) {
		return []LiveChannel{
			{ChannelID: "fresh-🎬", Channel: "streamer", StreamID: "s-new", StartedAt: "2026-09-05T11:00:00Z", FetchedAt: fresh},
			{ChannelID: "stale", Channel: "old", StreamID: "s-old", FetchedAt: stale},
		}, nil
	}
	store.findLiveSessionsChansFn = func(_ context.Context, ids []string) ([]Session, error) {
		if len(ids) != 1 || ids[0] != "fresh-🎬" {
			t.Fatalf("fresh channel query = %v", ids)
		}
		return []Session{{ChannelID: "fresh-🎬", StreamID: "s-old"}}, nil
	}
	var createdCreate bool
	store.createLiveSessionFn = func(_ context.Context, input CreateSessionInput) (*Session, error) {
		createdCreate = true
		if input.ChannelID != "fresh-🎬" || input.StreamID != "s-new" {
			t.Fatalf("create input = %+v", input)
		}
		return &Session{ID: bson.NewObjectID(), ChannelID: input.ChannelID, StreamID: input.StreamID, StartedAt: input.StartedAt, Status: "live"}, nil
	}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	recovered, count := svc.reconcileLiveSessionsFromCachedBoard(ctx, "snapshot_tick")
	if recovered != 1 || count != 1 || !createdCreate {
		t.Fatalf("reconcile = recovered %d count %d created %v", recovered, count, createdCreate)
	}

	// Cache read error is logged and returns zero counts.
	logger := &fakeLogger{}
	storeErr := &fakeStore{}
	storeErr.readCachedLiveBoardFn = func(context.Context) ([]LiveChannel, error) { return nil, errors.New("cache down") }
	svcErr := newTestService(storeErr, nil, nil, logger, clock)
	recovered, count = svcErr.reconcileLiveSessionsFromCachedBoard(ctx, "startup")
	if recovered != 0 || count != 0 {
		t.Fatalf("cache error counts = %d/%d", recovered, count)
	}
	if len(logger.records) == 0 || logger.records[0].message != "Failed reconciling live sessions from cached live board" {
		t.Fatalf("cache error log = %+v", logger.records)
	}
}

func TestReconcileStartupLoadsStreamersAndSampling(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)}
	store := &fakeStore{}
	listErr := false
	store.listTwitchStreamerIDsFn = func(context.Context) ([]string, error) {
		if listErr {
			return nil, errors.New("redis down")
		}
		return []string{"ch1"}, nil
	}
	store.findLiveSessionFn = func(_ context.Context, channelID string) (*Session, error) {
		return nil, nil
	}
	store.findSessionChanStreamFn = func(context.Context, string, string) (*Session, error) { return nil, nil }
	createdIDs := make([]string, 0)
	store.createLiveSessionFn = func(_ context.Context, input CreateSessionInput) (*Session, error) {
		createdIDs = append(createdIDs, input.StreamID)
		return &Session{ID: bson.NewObjectID(), ChannelID: input.ChannelID, StreamID: input.StreamID, StartedAt: input.StartedAt, Status: "live"}, nil
	}
	store.findActiveLiveSessionsFn = func(context.Context) ([]Session, error) { return []Session{}, nil }
	twitch := &fakeTwitch{fn: func(_ context.Context, _ platform.TwitchAuth, _ string, _ string, query url.Values, _ any) (platform.HelixResponse, error) {
		if query.Get("user_id") == "ch1" {
			return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"s-live","user_id":"ch1","user_login":"streamer🎬","started_at":"2026-09-05T11:00:00Z"}],"pagination":{}}`)}, nil
		}
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[],"pagination":{}}`)}, nil
	}}
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	svc.deps.Twitch = twitch
	events := svc.ReconcileLiveSessionsOnStartup(ctx)
	if events < 1 || len(createdIDs) != 1 || createdIDs[0] != "s-live" {
		t.Fatalf("startup events=%d created=%v", events, createdIDs)
	}
	logger := &fakeLogger{}
	storeErr := &fakeStore{}
	listErr = true
	storeErr.listTwitchStreamerIDsFn = store.listTwitchStreamerIDsFn
	svcErr := newTestService(storeErr, nil, nil, logger, clock)
	svcErr.ReconcileLiveSessionsOnStartup(ctx)
	found := false
	for _, record := range logger.records {
		if record.level == platform.LogLevelError && record.message == "Error in TwitchStreamers.getTwitchStreamers" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing startup streamer error log: %+v", logger.records)
	}
}
