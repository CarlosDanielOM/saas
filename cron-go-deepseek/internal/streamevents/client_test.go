package streamevents

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
	"dimacron/internal/streams"
)

type fakeEventRuntime struct {
	timelineEvents   []streams.DomainEvent
	analyticsEvents  []streams.DomainEvent
	operationsEvents []streams.DomainEvent
	timelineErr      error
	analyticsErr     error
	operationsErr    error
	enqueueErr       error
	reconcileErr     error
	recoverErr       error
	enqueued         []string
	reconciled       []string
	recovered        int
	lastCtxNil       bool
}

func (f *fakeEventRuntime) ApplyTimeline(ctx context.Context, event streams.DomainEvent) error {
	f.lastCtxNil = ctx == nil
	f.timelineEvents = append(f.timelineEvents, event)
	return f.timelineErr
}

func (f *fakeEventRuntime) ApplyStreamAnalytics(ctx context.Context, event streams.DomainEvent) error {
	f.lastCtxNil = ctx == nil
	f.analyticsEvents = append(f.analyticsEvents, event)
	return f.analyticsErr
}

func (f *fakeEventRuntime) ApplyStreamOperations(ctx context.Context, event streams.DomainEvent) error {
	f.lastCtxNil = ctx == nil
	f.operationsEvents = append(f.operationsEvents, event)
	return f.operationsErr
}

func (f *fakeEventRuntime) EnqueueOperationsReconciliation(_ context.Context, channelID string) error {
	f.enqueued = append(f.enqueued, channelID)
	return f.enqueueErr
}

func (f *fakeEventRuntime) ReconcileCurrentStreamOperations(_ context.Context, channelID string, _ int64) error {
	f.reconciled = append(f.reconciled, channelID)
	return f.reconcileErr
}

func (f *fakeEventRuntime) RecoverStreamOperationsReconciliations(_ context.Context) error {
	f.recovered++
	return f.recoverErr
}

func streamEventForTest() domain.StreamEvent {
	now := time.Date(2026, 12, 17, 10, 11, 12, 345000000, time.UTC)
	return domain.StreamEvent{
		ID:            bson.NewObjectID(),
		EventKey:      "twitch-eventsub:receipt-ñ😀:stream.started",
		Source:        "twitch-eventsub",
		SourceEventID: "receipt-ñ😀",
		Type:          "stream.started",
		Topic:         domain.TopicChannel,
		SchemaVersion: 1,
		OwnerUserID:   "64b000000000000000000001",
		ChannelID:     "canal-ñ😀",
		StreamID:      "stream-日本語",
		OccurredAt:    now,
		JournaledAt:   now.Add(time.Second),
		Payload:       map[string]any{"event": map[string]any{"user_name": "Ñandú😀"}},
		Metadata:      map[string]any{"note": "multibyte-日本語"},
		ExpiresAt:     now.Add(24 * time.Hour),
	}
}

func TestClientImplementsDomainDepsAndConvertsEvents(t *testing.T) {
	runtime := &fakeEventRuntime{}
	client := newClientWithRuntime(nil, runtime)
	event := streamEventForTest()
	if err := client.ApplyTimelineDomainEvent(nil, event); err != nil {
		t.Fatalf("timeline err = %v", err)
	}
	if err := client.ApplyStreamAnalyticsDomainEvent(context.Background(), event); err != nil {
		t.Fatalf("analytics err = %v", err)
	}
	if err := client.ApplyStreamOperationsDomainEvent(context.Background(), event); err != nil {
		t.Fatalf("operations err = %v", err)
	}
	if runtime.lastCtxNil {
		t.Fatal("nil context was passed to runtime")
	}
	if len(runtime.timelineEvents) != 1 || len(runtime.analyticsEvents) != 1 || len(runtime.operationsEvents) != 1 {
		t.Fatalf("runtime calls = %d/%d/%d", len(runtime.timelineEvents), len(runtime.analyticsEvents), len(runtime.operationsEvents))
	}
	got := runtime.timelineEvents[0]
	if got.ID != event.ID || got.EventKey != event.EventKey || got.Source != event.Source ||
		got.Type != event.Type || got.Topic != "channel" || got.SchemaVersion != 1 ||
		got.OwnerUserID != event.OwnerUserID || got.ChannelID != "canal-ñ😀" ||
		got.StreamID != "stream-日本語" || !got.OccurredAt.Equal(event.OccurredAt) ||
		!got.JournaledAt.Equal(event.JournaledAt) || !got.ExpiresAt.Equal(event.ExpiresAt) {
		t.Fatalf("converted event = %#v", got)
	}
	if got.Metadata["note"] != "multibyte-日本語" {
		t.Fatalf("metadata lost UTF-8: %#v", got.Metadata)
	}
	if got.Payload["event"].(map[string]any)["user_name"] != "Ñandú😀" {
		t.Fatalf("payload lost UTF-8: %#v", got.Payload)
	}
}

func TestClientMapsPrerequisiteAndPropagatesProviderErrors(t *testing.T) {
	prerequisite := &streams.PrerequisiteMissingError{Prerequisite: "metric-session:canal-ñ😀:2026-12-17T10:11:12.345Z"}
	runtime := &fakeEventRuntime{analyticsErr: prerequisite}
	client := newClientWithRuntime(nil, runtime)
	err := client.ApplyStreamAnalyticsDomainEvent(context.Background(), streamEventForTest())
	var missing *domain.PrerequisiteMissingError
	if !errors.As(err, &missing) || missing.Prerequisite != prerequisite.Prerequisite || missing.Kind() != "metric" {
		t.Fatalf("mapped err = %#v", err)
	}

	providerErr := errors.New("provider unavailable 日本")
	runtime = &fakeEventRuntime{operationsErr: providerErr}
	client = newClientWithRuntime(nil, runtime)
	err = client.ApplyStreamOperationsDomainEvent(context.Background(), streamEventForTest())
	if !errors.Is(err, providerErr) {
		t.Fatalf("provider err = %v", err)
	}
	if mapPrerequisiteError(nil) != nil {
		t.Fatal("nil error did not map to nil")
	}
}

func TestClientReconciliationDelegates(t *testing.T) {
	runtime := &fakeEventRuntime{}
	client := newClientWithRuntime(nil, runtime)
	if err := client.EnqueueStreamOperationsReconciliation(context.Background(), "canal-ñ😀"); err != nil {
		t.Fatalf("enqueue err = %v", err)
	}
	if err := client.ReconcileCurrentStreamOperations(context.Background(), "canal-ñ😀", 3); err != nil {
		t.Fatalf("reconcile err = %v", err)
	}
	if err := client.RecoverStreamOperationsReconciliations(context.Background()); err != nil {
		t.Fatalf("recover err = %v", err)
	}
	if len(runtime.enqueued) != 1 || runtime.enqueued[0] != "canal-ñ😀" ||
		len(runtime.reconciled) != 1 || runtime.reconciled[0] != "canal-ñ😀" || runtime.recovered != 1 {
		t.Fatalf("reconciliation calls = %#v %#v %d", runtime.enqueued, runtime.reconciled, runtime.recovered)
	}
}

func TestClientNewWithoutEnvironmentFailsHonestly(t *testing.T) {
	client := New(nil)
	if client == nil {
		t.Fatal("New(nil) returned nil")
	}
	if err := client.ApplyTimelineDomainEvent(context.Background(), streamEventForTest()); err == nil ||
		!strings.Contains(err.Error(), "environment unavailable") {
		t.Fatalf("err = %v", err)
	}
	if err := client.Close(context.Background()); err != nil {
		t.Fatalf("Close err = %v", err)
	}
}

type fakeWidgetPublisher struct {
	channels []string
}

func (f *fakeWidgetPublisher) RequestWidgetSessionRefresh(channel string) {
	f.channels = append(f.channels, channel)
}

func TestWidgetRefreshStoreIsBestEffort(t *testing.T) {
	publisher := &fakeWidgetPublisher{}
	store := widgetRefreshStore{publisher: publisher}
	if err := store.PublishWidgetSessionRefresh(context.Background(), "canal-ñ😀"); err != nil {
		t.Fatalf("publish err = %v", err)
	}
	if len(publisher.channels) != 1 || publisher.channels[0] != "canal-ñ😀" {
		t.Fatalf("publisher channels = %#v", publisher.channels)
	}
}

type fakeTwitch struct {
	response platform.HelixResponse
	err      error
	calls    []fakeTwitchCall
}

type fakeTwitchCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
}

func (f *fakeTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, _ any) (platform.HelixResponse, error) {
	f.calls = append(f.calls, fakeTwitchCall{auth: auth, method: method, path: path, query: query})
	return f.response, f.err
}

func TestCurrentStreamIsLiveProviderBehavior(t *testing.T) {
	env := &platform.Env{Twitch: &fakeTwitch{response: platform.HelixResponse{
		Status: http.StatusOK,
		Body:   []byte(`{"data":[{"id":"stream-1"}]}`),
	}}}
	live, err := currentStreamIsLive(context.Background(), env, "canal-ñ😀")
	if err != nil || !live {
		t.Fatalf("live=%v err=%v", live, err)
	}
	call := env.Twitch.(*fakeTwitch).calls[0]
	if call.auth.Kind != platform.TwitchAuthApp || call.method != http.MethodGet || call.path != "streams" ||
		call.query.Get("user_id") != "canal-ñ😀" {
		t.Fatalf("call = %#v", call)
	}

	env = &platform.Env{Twitch: &fakeTwitch{response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)}}}
	live, err = currentStreamIsLive(context.Background(), env, "channel-1")
	if err != nil || live {
		t.Fatalf("offline live=%v err=%v", live, err)
	}

	env = &platform.Env{Twitch: &fakeTwitch{err: errors.New("token unavailable")}}
	if _, err := currentStreamIsLive(context.Background(), env, "channel-1"); err == nil ||
		err.Error() != "Failed to get Twitch app token" {
		t.Fatalf("header err = %v", err)
	}

	env = &platform.Env{Twitch: &fakeTwitch{response: platform.HelixResponse{Status: http.StatusServiceUnavailable}}}
	if _, err := currentStreamIsLive(context.Background(), env, "channel-1"); err == nil ||
		err.Error() != "Twitch streams lookup failed (503)" {
		t.Fatalf("status err = %v", err)
	}

	env = &platform.Env{Twitch: &fakeTwitch{response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{}`)}}}
	if _, err := currentStreamIsLive(context.Background(), env, "channel-1"); err == nil ||
		err.Error() != "Invalid Twitch streams response" {
		t.Fatalf("data err = %v", err)
	}

	env = &platform.Env{Twitch: &fakeTwitch{response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{`)}}}
	if _, err := currentStreamIsLive(context.Background(), env, "channel-1"); err == nil {
		t.Fatal("invalid JSON did not fail")
	}
}

func TestOperationsBackendNowUsesInjectedClock(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	ops := &operationsBackend{env: &platform.Env{Clock: fakeClock{now: now}}}
	if got := ops.Now(); !got.Equal(now) {
		t.Fatalf("Now = %s, want %s", got, now)
	}
}

type fakeClock struct {
	now time.Time
}

func (f fakeClock) Now() time.Time                             { return f.now }
func (f fakeClock) After(time.Duration) <-chan time.Time       { return make(chan time.Time) }
func (f fakeClock) Sleep(context.Context, time.Duration) error { return nil }
