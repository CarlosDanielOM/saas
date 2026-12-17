package streamevents

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/domain"
	"dimacron/internal/integrations/twitch"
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

type optionsTwitch struct {
	response    platform.HelixResponse
	helixCalls  int
	optionCalls int
	auths       []platform.TwitchAuth
	methods     []string
	paths       []string
	queries     []url.Values
	options     []twitch.HelixOptions
}

func (f *optionsTwitch) Helix(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
	f.helixCalls++
	return platform.HelixResponse{}, errors.New("direct Helix must not be used")
}

func (f *optionsTwitch) HelixWithOptions(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, _ any, options twitch.HelixOptions) (platform.HelixResponse, error) {
	f.optionCalls++
	f.auths = append(f.auths, auth)
	f.methods = append(f.methods, method)
	f.paths = append(f.paths, path)
	copied := url.Values{}
	for key, values := range query {
		copied[key] = append([]string(nil), values...)
	}
	f.queries = append(f.queries, copied)
	f.options = append(f.options, options)
	return f.response, nil
}

func TestCurrentStreamIsLiveUsesSharedRetryWrapperAndUTF8(t *testing.T) {
	ctx := context.Background()
	channelID := "canal-ñ😀"
	wantURL := "https://api.twitch.tv/helix/streams?" + url.Values{"user_id": {channelID}}.Encode()
	client := &optionsTwitch{response: platform.HelixResponse{
		Status: http.StatusOK,
		Body:   []byte(`{"data":[{"id":"stream-🎬","user_id":"canal-ñ😀"}]}`),
	}}
	env := &platform.Env{Twitch: client}
	live, err := currentStreamIsLive(ctx, env, channelID)
	if err != nil || !live {
		t.Fatalf("live=%v err=%v", live, err)
	}
	if client.helixCalls != 0 || client.optionCalls != 1 {
		t.Fatalf("helix calls=%d options calls=%d, want direct=0 wrapper=1", client.helixCalls, client.optionCalls)
	}
	options := client.options[0]
	if options.DisableRetries {
		t.Fatalf("options = %+v, want retries enabled for baseline wrapper", options)
	}
	if len(options.RetryDelays) != 0 {
		t.Fatalf("retry delays = %v, want integration defaults", options.RetryDelays)
	}
	if options.Operation != "reconcile_current_stream" || options.RequestMethod != http.MethodGet ||
		options.RequestURL != wantURL || options.Worker != "" || options.Context != nil {
		t.Fatalf("options = %+v, want baseline reconcile_current_stream attributes", options)
	}
	auth := client.auths[0]
	if auth.Kind != platform.TwitchAuthApp || auth.ChannelID != "" || auth.RejectedAccessToken != "" {
		t.Fatalf("auth = %+v, want app auth", auth)
	}
	if client.methods[0] != http.MethodGet || client.paths[0] != "streams" {
		t.Fatalf("request = %s %s, want GET streams", client.methods[0], client.paths[0])
	}
	query := client.queries[0]
	if values := query["user_id"]; len(values) != 1 || values[0] != channelID || !utf8.ValidString(values[0]) {
		t.Fatalf("query user_id = %#v, want UTF-8 %q", values, channelID)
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
