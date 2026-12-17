package streams

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type fakeOperations struct {
	now        time.Time
	calls      []string
	progress   map[string]StepOutcome
	authReason string
	authSkip   bool
	authErr    error
	newer      bool
	newerErr   error
	writeErr   error

	editors  ResultCall
	vips     ResultCall
	rewards  ResultCall
	localErr map[string]error
}

type ResultCall struct {
	result *OperationResult
	err    error
	calls  []string
}

func newFakeOperations() *fakeOperations {
	return &fakeOperations{
		now:      time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC),
		progress: map[string]StepOutcome{},
		localErr: map[string]error{},
	}
}
func (o *fakeOperations) Now() time.Time { return o.now }
func (o *fakeOperations) LoadChannelTimersIntoCache(_ context.Context, channelID string) error {
	o.calls = append(o.calls, "load-timers:"+channelID)
	return o.localErr["timers"]
}
func (o *fakeOperations) UnloadChannelTimersFromCache(_ context.Context, channelID string) error {
	o.calls = append(o.calls, "unload-timers:"+channelID)
	return o.localErr["timers"]
}
func (o *fakeOperations) GetChannelEditors(_ context.Context, channelID string, cache bool) (OperationResult, error) {
	o.calls = append(o.calls, "editors:"+channelID)
	if o.editors.err != nil {
		return OperationResult{}, o.editors.err
	}
	if o.editors.result != nil {
		return *o.editors.result, nil
	}
	return OperationResult{Error: false}, nil
}
func (o *fakeOperations) LoadChannelAdminsIntoCache(_ context.Context, channelID string) error {
	o.calls = append(o.calls, "load-admins:"+channelID)
	return o.localErr["admins"]
}
func (o *fakeOperations) UnVIPExpiredUser(_ context.Context, broadcasterUserID, broadcasterUserLogin string) (*OperationResult, error) {
	o.calls = append(o.calls, "expire-vips:"+broadcasterUserID+":"+broadcasterUserLogin)
	if o.vips.err != nil {
		return nil, o.vips.err
	}
	if o.vips.result != nil {
		result := *o.vips.result
		return &result, nil
	}
	return &OperationResult{Error: true, Message: "No VIPs found", Type: "no_vips_found"}, nil
}
func (o *fakeOperations) ResetRedemptionCost(_ context.Context, channelID string) (OperationResult, error) {
	o.calls = append(o.calls, "reset-rewards:"+channelID)
	if o.rewards.err != nil {
		return OperationResult{}, o.rewards.err
	}
	if o.rewards.result != nil {
		return *o.rewards.result, nil
	}
	return OperationResult{Error: true, Message: "No rewards found", Type: "no_rewards_found"}, nil
}
func (o *fakeOperations) ResetSumimetro(_ context.Context, channelID string) error {
	o.calls = append(o.calls, "reset-sumimetro:"+channelID)
	return o.localErr["sumimetro"]
}
func (o *fakeOperations) ClearChannelCache(_ context.Context, channelID string) error {
	o.calls = append(o.calls, "clear-channel:"+channelID)
	return o.localErr["channel_cache"]
}
func (o *fakeOperations) ClearSpeechFiles(_ context.Context, channelID string) error {
	o.calls = append(o.calls, "clear-speech:"+channelID)
	return o.localErr["speech"]
}
func (o *fakeOperations) ClearHistory(_ context.Context, channelID string) error {
	o.calls = append(o.calls, "clear-history:"+channelID)
	return o.localErr["history"]
}
func (o *fakeOperations) HasNewerLifecycleEvent(_ context.Context, event DomainEvent) (bool, error) {
	o.calls = append(o.calls, "newer-check")
	return o.newer, o.newerErr
}
func (o *fakeOperations) GetAuthSkipReason(_ context.Context, channelID string) (string, bool, error) {
	if o.authErr != nil {
		return "", false, o.authErr
	}
	return o.authReason, o.authSkip, nil
}
func (o *fakeOperations) ReadProgress(_ context.Context, event DomainEvent) (map[string]StepOutcome, error) {
	out := make(map[string]StepOutcome, len(o.progress))
	for key, value := range o.progress {
		out[key] = value
	}
	return out, nil
}
func (o *fakeOperations) WriteProgress(_ context.Context, event DomainEvent, step string, outcome StepOutcome) error {
	if o.writeErr != nil {
		return o.writeErr
	}
	o.calls = append(o.calls, "write:"+step+":"+outcome.Status)
	o.progress[step] = outcome
	return nil
}

func operationsEvent(eventType, source string) DomainEvent {
	at := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	return DomainEvent{
		EventKey: "event:" + eventType, Source: source, Type: eventType, ChannelID: "channel-1",
		OccurredAt: at, JournaledAt: at,
		Payload: map[string]any{"event": map[string]any{
			"broadcaster_user_id": "channel-1", "broadcaster_user_login": "streamer_日本",
		}},
	}
}

func TestApplyStreamOperationsStartedAndEndedOrder(t *testing.T) {
	ctx := context.Background()
	ops := newFakeOperations()
	if err := ApplyStreamOperationsDomainEvent(ctx, operationsEvent("stream.started", "twitch-eventsub"), ops); err != nil {
		t.Fatal(err)
	}
	wantStarted := []string{
		"load-timers:channel-1", "editors:channel-1", "load-admins:channel-1",
		"expire-vips:channel-1:streamer_日本",
	}
	// Filter out write/newer-check entries for effect order.
	effects := make([]string, 0)
	for _, call := range ops.calls {
		if !strings.HasPrefix(call, "write:") && call != "newer-check" {
			effects = append(effects, call)
		}
	}
	if strings.Join(effects, "|") != strings.Join(wantStarted, "|") {
		t.Fatalf("started effects = %v, want %v", effects, wantStarted)
	}

	ops2 := newFakeOperations()
	if err := ApplyStreamOperationsDomainEvent(ctx, operationsEvent("stream.ended", "twitch-eventsub"), ops2); err != nil {
		t.Fatal(err)
	}
	effects = effects[:0]
	for _, call := range ops2.calls {
		if !strings.HasPrefix(call, "write:") && call != "newer-check" {
			effects = append(effects, call)
		}
	}
	wantEnded := []string{
		"unload-timers:channel-1", "reset-rewards:channel-1", "reset-sumimetro:channel-1",
		"clear-channel:channel-1", "clear-speech:channel-1", "clear-history:channel-1",
		"editors:channel-1", "load-admins:channel-1",
	}
	if strings.Join(effects, "|") != strings.Join(wantEnded, "|") {
		t.Fatalf("ended effects = %v, want %v", effects, wantEnded)
	}
}

func TestApplyStreamOperationsRetryReceiptsAndAuthSkips(t *testing.T) {
	ctx := context.Background()
	ops := newFakeOperations()
	ops.editors.err = errors.New("provider unavailable")
	event := operationsEvent("stream.started", "twitch-eventsub")
	err := ApplyStreamOperationsDomainEvent(ctx, event, ops)
	if err == nil || !strings.Contains(err.Error(), "provider unavailable") {
		t.Fatalf("error = %v", err)
	}
	if ops.progress["editors"].Status != "failed" || ops.progress["admins"].Status != "completed" || ops.progress["vips"].Status != "completed" {
		t.Fatalf("progress = %+v", ops.progress)
	}
	ops.calls = nil
	ops.editors.err = nil
	if err := ApplyStreamOperationsDomainEvent(ctx, event, ops); err != nil {
		t.Fatal(err)
	}
	// Completed/skipped steps do not repeat; only the failed editors step reruns.
	if len(ops.calls) == 0 || ops.calls[len(ops.calls)-1] != "write:editors:completed" {
		t.Fatalf("retry calls = %v", ops.calls)
	}
	for _, call := range ops.calls {
		if strings.HasPrefix(call, "load-timers") || strings.HasPrefix(call, "load-admins") || strings.HasPrefix(call, "expire-vips") {
			t.Fatalf("retry repeated completed effect: %v", ops.calls)
		}
	}

	// auth_required result becomes skipped with prefix; disabled auth skips only twitch steps.
	opsAuth := newFakeOperations()
	opsAuth.editors.result = &OperationResult{Error: true, Type: "auth_required", Message: "Twitch rejected access"}
	if err := ApplyStreamOperationsDomainEvent(ctx, event, opsAuth); err != nil {
		t.Fatal(err)
	}
	if opsAuth.progress["editors"].Status != "skipped" || !strings.HasPrefix(opsAuth.progress["editors"].Reason, "auth_required: ") {
		t.Fatalf("auth progress = %+v", opsAuth.progress)
	}
	opsDisabled := newFakeOperations()
	opsDisabled.authSkip = true
	opsDisabled.authReason = "permissions_disabled"
	if err := ApplyStreamOperationsDomainEvent(ctx, operationsEvent("stream.ended", "twitch-eventsub"), opsDisabled); err != nil {
		t.Fatal(err)
	}
	if opsDisabled.progress["rewards"].Status != "skipped" || opsDisabled.progress["editors"].Status != "skipped" ||
		opsDisabled.progress["admins"].Status != "completed" {
		t.Fatalf("disabled progress = %+v", opsDisabled.progress)
	}
	for _, call := range opsDisabled.calls {
		if strings.HasPrefix(call, "reset-rewards") || strings.HasPrefix(call, "editors:") {
			t.Fatalf("disabled auth ran twitch effect: %v", opsDisabled.calls)
		}
	}

	// Authoritative auth lookup failures are retried and do not stop local steps.
	opsAuthErr := newFakeOperations()
	opsAuthErr.authErr = errors.New("Mongo unavailable")
	err = ApplyStreamOperationsDomainEvent(ctx, event, opsAuthErr)
	if err == nil || !strings.Contains(err.Error(), "Mongo unavailable") {
		t.Fatalf("auth lookup error = %v", err)
	}
	if opsAuthErr.progress["editors"].Status != "failed" || opsAuthErr.progress["admins"].Status != "completed" {
		t.Fatalf("auth lookup progress = %+v", opsAuthErr.progress)
	}
}

func TestApplyStreamOperationsFiltersNewerTestAndUTF8Truncation(t *testing.T) {
	ctx := context.Background()
	// Test source and unrelated types have no side effects.
	ops := newFakeOperations()
	if err := ApplyStreamOperationsDomainEvent(ctx, operationsEvent("stream.started", "twitch-eventsub-test"), ops); err != nil {
		t.Fatal(err)
	}
	if err := ApplyStreamOperationsDomainEvent(ctx, operationsEvent("channel.follow.received", "twitch-eventsub"), ops); err != nil {
		t.Fatal(err)
	}
	if len(ops.calls) != 0 {
		t.Fatalf("test/unrelated side effects: %v", ops.calls)
	}
	// Newer lifecycle observed before start skips all work.
	opsNewer := newFakeOperations()
	opsNewer.newer = true
	if err := ApplyStreamOperationsDomainEvent(ctx, operationsEvent("stream.started", "twitch-eventsub"), opsNewer); err != nil {
		t.Fatal(err)
	}
	if len(opsNewer.calls) != 1 || opsNewer.calls[0] != "newer-check" {
		t.Fatalf("newer calls = %v", opsNewer.calls)
	}
	// Long multibyte failure messages are bounded without splitting UTF-8.
	opsLong := newFakeOperations()
	opsLong.editors.err = errors.New(strings.Repeat("🎬日本é", 4000))
	if err := ApplyStreamOperationsDomainEvent(ctx, operationsEvent("stream.started", "twitch-eventsub"), opsLong); err == nil {
		t.Fatal("expected failure")
	}
	failed := opsLong.progress["editors"]
	if failed.Status != "failed" || !utf8.ValidString(failed.Reason) || utf8.RuneCountInString(failed.Reason) != 8000 {
		t.Fatalf("bounded reason runes=%d valid=%v", utf8.RuneCountInString(failed.Reason), utf8.ValidString(failed.Reason))
	}
}

func TestReconcileCurrentStreamOperationsStateAndAuth(t *testing.T) {
	ctx := context.Background()
	ops := newFakeOperations()
	live := true
	lookupCalls := 0
	liveFn := func(context.Context, string) (bool, error) {
		lookupCalls++
		return live, nil
	}
	if err := ReconcileCurrentStreamOperations(ctx, "channel-1", 7, ops, liveFn); err != nil {
		t.Fatal(err)
	}
	if lookupCalls != 1 || ops.progress["admins"].Status != "completed" || ops.progress["editors"].Status != "completed" || ops.progress["vips"].Status != "completed" {
		t.Fatalf("reconcile progress = %+v lookups=%d", ops.progress, lookupCalls)
	}

	// Retry uses current state: editor failed first, then stream offline resets rewards while retaining admin receipt.
	ops2 := newFakeOperations()
	ops2.editors.err = errors.New("provider down")
	if err := ReconcileCurrentStreamOperations(ctx, "channel-1", 1, ops2, func(context.Context, string) (bool, error) { return true, nil }); err == nil {
		t.Fatal("expected editor failure")
	}
	adminAt := ops2.progress["admins"].At
	ops2.editors.err = nil
	if err := ReconcileCurrentStreamOperations(ctx, "channel-1", 1, ops2, func(context.Context, string) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	if ops2.progress["rewards"].Status != "completed" || !ops2.progress["admins"].At.Equal(adminAt) {
		t.Fatalf("retry state progress = %+v", ops2.progress)
	}

	// Disabled auth records skips without Twitch calls.
	ops3 := newFakeOperations()
	ops3.authSkip = true
	ops3.authReason = "account_deactivated"
	if err := ReconcileCurrentStreamOperations(ctx, "channel-1", 2, ops3, func(context.Context, string) (bool, error) {
		t.Fatal("live lookup must not run with disabled auth")
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if ops3.progress["editors"].Status != "skipped" || ops3.progress["stream"].Status != "skipped" {
		t.Fatalf("disabled auth progress = %+v", ops3.progress)
	}

	// Stream lookup failure is recorded as a stream failure, not an abort before admins/editors.
	ops4 := newFakeOperations()
	err := ReconcileCurrentStreamOperations(ctx, "channel-1", 3, ops4, func(context.Context, string) (bool, error) {
		return false, errors.New("Twitch streams lookup failed (503)")
	})
	if err == nil || !strings.Contains(err.Error(), "stream: Twitch streams lookup failed (503)") {
		t.Fatalf("stream lookup failure = %v", err)
	}
	if ops4.progress["admins"].Status != "completed" || ops4.progress["editors"].Status != "completed" {
		t.Fatalf("other steps should retain completed receipts: %+v", ops4.progress)
	}
}

type wrapperTwitch struct {
	response    platform.HelixResponse
	helixCalls  int
	optionCalls int
	auths       []platform.TwitchAuth
	methods     []string
	paths       []string
	queries     []url.Values
	options     []twitch.HelixOptions
}

func (f *wrapperTwitch) Helix(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
	f.helixCalls++
	return platform.HelixResponse{}, errors.New("direct Helix must not be used")
}

func (f *wrapperTwitch) HelixWithOptions(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, _ any, options twitch.HelixOptions) (platform.HelixResponse, error) {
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

func TestCurrentStreamIsLiveUsesRetryWrapperAndUTF8(t *testing.T) {
	ctx := context.Background()
	channelID := "channel-🎬é日本"
	wantURL := "https://api.twitch.tv/helix/streams?" + url.Values{"user_id": {channelID}}.Encode()
	client := &wrapperTwitch{response: platform.HelixResponse{
		Status: http.StatusOK,
		Body:   []byte(`{"data":[{"id":"s-🎬","user_id":"channel-🎬é日本","user_login":"streamer_日本","user_name":"配信者🎬","title":"題名🎬"}]}`),
	}}
	svc := &Service{deps: Deps{Twitch: client}}
	live, err := svc.currentStreamIsLive(ctx, channelID)
	if err != nil {
		t.Fatalf("currentStreamIsLive: %v", err)
	}
	if !live {
		t.Fatal("expected live stream")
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

	client.response = platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)}
	live, err = svc.currentStreamIsLive(ctx, channelID)
	if err != nil || live {
		t.Fatalf("offline lookup live=%v err=%v", live, err)
	}

	direct := &fakeTwitch{fn: func(_ context.Context, _ platform.TwitchAuth, method, path string, query url.Values, _ any) (platform.HelixResponse, error) {
		if method != http.MethodGet || path != "streams" || query.Get("user_id") != channelID {
			t.Fatalf("direct call = %s %s %v", method, path, query)
		}
		return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"user_id":"` + channelID + `"}]}`)}, nil
	}}
	directSvc := &Service{deps: Deps{Twitch: direct}}
	live, err = directSvc.currentStreamIsLive(ctx, channelID)
	if err != nil || !live || len(direct.calls) != 1 {
		t.Fatalf("direct fallback live=%v err=%v calls=%d", live, err, len(direct.calls))
	}
	if got := direct.calls[0].Get("user_id"); got != channelID || !utf8.ValidString(got) {
		t.Fatalf("direct query user_id = %q, want UTF-8 %q", got, channelID)
	}
}

type fakeReconcileStore struct {
	rows      []ReconciliationRow
	claims    int
	failed    []string
	completed []string
	cleared   []string
	now       time.Time
	failErr   error
}

func (s *fakeReconcileStore) EnqueueReconciliation(_ context.Context, channelID string, now time.Time) error {
	s.rows = append(s.rows, ReconciliationRow{ID: channelID, Revision: 1, Pending: true, NextAttemptAt: now})
	return nil
}
func (s *fakeReconcileStore) ClaimReconciliation(_ context.Context, now time.Time, token string) (*ReconciliationRow, error) {
	if len(s.rows) == 0 {
		return nil, nil
	}
	row := s.rows[0]
	s.rows = s.rows[1:]
	row.LeaseToken = token
	row.LeaseUntil = &now
	s.claims++
	return &row, nil
}
func (s *fakeReconcileStore) FailReconciliation(_ context.Context, row ReconciliationRow, token, failure string, nextAttemptAt, now time.Time) error {
	if s.failErr != nil {
		return s.failErr
	}
	if row.LeaseToken != token {
		return errors.New("lease token mismatch")
	}
	s.failed = append(s.failed, row.ID+":"+failure+":"+nextAttemptAt.UTC().Format(time.RFC3339))
	return nil
}
func (s *fakeReconcileStore) CompleteReconciliation(_ context.Context, row ReconciliationRow, token string, now time.Time) error {
	if row.LeaseToken != token {
		return errors.New("lease token mismatch")
	}
	s.completed = append(s.completed, row.ID)
	return nil
}
func (s *fakeReconcileStore) ClearReconciliationLease(_ context.Context, id, token string) error {
	s.cleared = append(s.cleared, id+":"+token)
	return nil
}

func TestRecoverStreamOperationsBoundedFailuresAndCompletion(t *testing.T) {
	ctx := context.Background()
	store := &fakeReconcileStore{}
	ops := newFakeOperations()
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	store.rows = []ReconciliationRow{
		{ID: "c-fail", Revision: 2, Pending: true},
		{ID: "c-ok", Revision: 1, Pending: true},
	}
	liveCalls := 0
	failFirst := true
	liveFn := func(_ context.Context, channelID string) (bool, error) {
		liveCalls++
		if channelID == "c-fail" && failFirst {
			failFirst = false
			return false, errors.New("provider down")
		}
		return false, nil
	}
	if err := RecoverStreamOperationsReconciliations(ctx, store, ops, liveFn); err != nil {
		t.Fatal(err)
	}
	if len(store.failed) != 1 || !strings.HasPrefix(store.failed[0], "c-fail:stream: provider down:") {
		t.Fatalf("failed = %v", store.failed)
	}
	if len(store.completed) != 1 || store.completed[0] != "c-ok" {
		t.Fatalf("completed = %v", store.completed)
	}
	if len(store.cleared) != 2 {
		t.Fatalf("cleared leases = %v", store.cleared)
	}
	if !strings.HasSuffix(store.failed[0], now.Add(time.Minute).Format(time.RFC3339)) {
		t.Fatalf("retry nextAttemptAt not +60s: %s", store.failed[0])
	}

	// At most ten rows are claimed per pass.
	store2 := &fakeReconcileStore{}
	for i := 0; i < 12; i++ {
		store2.rows = append(store2.rows, ReconciliationRow{ID: "c", Revision: int64(i + 1), Pending: true})
	}
	if err := RecoverStreamOperationsReconciliations(ctx, store2, ops, func(context.Context, string) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	if store2.claims != 10 || len(store2.rows) != 2 {
		t.Fatalf("bounded claims = %d remaining=%d", store2.claims, len(store2.rows))
	}

	// Service enqueue uses injected clock and passes channel ID.
	store3 := &fakeReconcileStore{}
	svc := &Service{deps: Deps{Reconciliations: store3, Clock: &fakeClock{now: now}}}
	svc.clock = &fakeClock{now: now}
	if err := svc.EnqueueStreamOperationsReconciliation(ctx, "channel-🎬"); err != nil {
		t.Fatal(err)
	}
	if len(store3.rows) != 1 || store3.rows[0].ID != "channel-🎬" || !store3.rows[0].NextAttemptAt.Equal(now) {
		t.Fatalf("enqueued row = %+v", store3.rows)
	}
}
