package chatlogretention

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/qdrant"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type stubHTTP func(*http.Request) (*http.Response, error)

func (f stubHTTP) Do(req *http.Request) (*http.Response, error) { return f(req) }

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time                             { return c.now }
func (c *fixedClock) After(time.Duration) <-chan time.Time       { return make(chan time.Time) }
func (c *fixedClock) Sleep(context.Context, time.Duration) error { return nil }

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

type fakeQdrant struct {
	facetFn  func(context.Context, string, qdrant.FacetRequest) (qdrant.FacetResult, error)
	countFn  func(context.Context, string, qdrant.CountRequest) (int64, error)
	deleteFn func(context.Context, string, qdrant.DeleteRequest, bool) error
}

func (f *fakeQdrant) Facet(ctx context.Context, col string, req qdrant.FacetRequest) (qdrant.FacetResult, error) {
	return f.facetFn(ctx, col, req)
}
func (f *fakeQdrant) Count(ctx context.Context, col string, req qdrant.CountRequest) (int64, error) {
	return f.countFn(ctx, col, req)
}
func (f *fakeQdrant) Delete(ctx context.Context, col string, req qdrant.DeleteRequest, wait bool) error {
	return f.deleteFn(ctx, col, req, wait)
}

type fakeUserLookup struct {
	users map[string]billing.User
	err   error
}

func (f *fakeUserLookup) FindByTwitchChannelID(_ context.Context, channelID string) (billing.User, bool, error) {
	if f.err != nil {
		return billing.User{}, false, f.err
	}
	u, ok := f.users[channelID]
	return u, ok, nil
}

type fakeRunState struct {
	completed   string
	attempts    map[string]int
	readErr     error
	recordCalls int
	markCalls   int
}

func (s *fakeRunState) ShouldCatchUp(_ context.Context, today string) (bool, error) {
	if s.readErr != nil {
		return false, s.readErr
	}
	if s.completed == today {
		return false, nil
	}
	return s.attempts[today] < MaxRunsPerDay, nil
}

func (s *fakeRunState) RecordAttempt(_ context.Context, day string) error {
	s.recordCalls++
	if s.attempts == nil {
		s.attempts = map[string]int{}
	}
	s.attempts[day]++
	return nil
}

func (s *fakeRunState) MarkCompleted(_ context.Context, day string) error {
	s.markCalls++
	s.completed = day
	return nil
}

func TestCutoffsAndUTCMidnight(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for tier, days := range map[string]int64{billing.Free: 15, billing.Premium: 45, billing.Pro: 120} {
		cutoff, err := RetentionCutoffUnix(tier, now)
		if err != nil {
			t.Fatalf("tier %s: %v", tier, err)
		}
		if want := now.Unix() - days*86_400; cutoff != want {
			t.Errorf("tier %s: got %d, want %d", tier, cutoff, want)
		}
	}
	if _, err := RetentionCutoffUnix("enterprise", now); err == nil {
		t.Fatal("expected error for unknown retention tier")
	}
	if got := shared.NextUTCMidnight(now); !got.Equal(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("NextUTCMidnight: got %s", got)
	}
	if UTCDay(now) != "2026-12-10" {
		t.Fatalf("UTCDay: got %q", UTCDay(now))
	}
}

func TestListChatLogChannelsPaginationAndSanitization(t *testing.T) {
	all := []string{"a", "b", "c", "d", "sofía_🎮"}
	var exceptCalls [][]string
	client := &fakeQdrant{
		facetFn: func(_ context.Context, col string, req qdrant.FacetRequest) (qdrant.FacetResult, error) {
			if col != qdrant.ChatLogsCollection || req.Key != "channel_id" || !req.Exact {
				t.Fatalf("unexpected facet request: col=%s req=%+v", col, req)
			}
			var excluded []string
			if req.Filter != nil && len(req.Filter.Must) > 0 && req.Filter.Must[0].Match != nil {
				excluded = req.Filter.Must[0].Match.Except
			}
			exceptCalls = append(exceptCalls, excluded)
			var hits []qdrant.FacetHit
			for _, ch := range all {
				if slices.Contains(excluded, ch) {
					continue
				}
				hits = append(hits, qdrant.FacetHit{Value: ch, Count: 1})
				if len(hits) == req.Limit {
					break
				}
			}
			return qdrant.FacetResult{Hits: hits}, nil
		},
	}

	res, err := ListChatLogChannels(context.Background(), client, 2)
	if err != nil {
		t.Fatalf("ListChatLogChannels: %v", err)
	}
	if res.Truncated || !slices.Equal(res.Channels, all) {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(exceptCalls) != 3 || !slices.Equal(exceptCalls[2], []string{"a", "b", "c", "d"}) {
		t.Fatalf("unexpected except calls: %+v", exceptCalls)
	}

	// Stubborn server returning duplicates and blank values stops without looping forever.
	calls := 0
	stubborn := &fakeQdrant{
		facetFn: func(_ context.Context, _ string, _ qdrant.FacetRequest) (qdrant.FacetResult, error) {
			calls++
			return qdrant.FacetResult{Hits: []qdrant.FacetHit{{Value: "a", Count: 2}, {Value: " ", Count: 1}}}, nil
		},
	}
	res2, err := ListChatLogChannels(context.Background(), stubborn, 2)
	if err != nil {
		t.Fatalf("stubborn ListChatLogChannels: %v", err)
	}
	if calls != 2 || res2.Truncated || !slices.Equal(res2.Channels, []string{"a"}) {
		t.Fatalf("stubborn result: calls=%d res=%+v", calls, res2)
	}
}

func TestTierResolutionViaSharedBillingAndRateLimitGuards(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	daysAgo := func(d int) string { return now.AddDate(0, 0, -d).Format(time.RFC3339) }
	inDays := func(d int) string { return now.AddDate(0, 0, d).Format(time.RFC3339) }

	subsByQuery := map[string][]map[string]any{
		"external_customer_id=mongo-1": {
			{"id": "sub-pastdue", "status": "past_due", "product_id": billing.ProProductID, "ended_at": nil, "ends_at": nil, "current_period_end": daysAgo(10)},
		},
		"customer_id=cust-1": {},
		"customer_id=cust-downgrade": {
			{"id": "sub-prem", "status": "active", "product_id": billing.PremiumProductID, "ended_at": nil, "ends_at": nil, "current_period_end": inDays(20)},
		},
	}

	env := &core.Env{
		Vars: core.MapVars{
			"POLARSH_OAT":          "polar_test_token",
			"POLARSH_API_BASE_URL": "https://polar.test",
		},
		Clock: &fixedClock{now: now},
		HTTP: stubHTTP(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query()
			if q.Get("customer_id") == "cust-429" {
				return jsonResp(429, `{"detail":"rate limited"}`), nil
			}
			if q.Get("customer_id") == "cust-503" {
				return jsonResp(503, `{"detail":"outage"}`), nil
			}
			key := "customer_id=" + q.Get("customer_id")
			if q.Get("external_customer_id") != "" {
				key = "external_customer_id=" + q.Get("external_customer_id")
			}
			items := subsByQuery[key]
			if items == nil {
				items = []map[string]any{}
			}
			body, _ := json.Marshal(map[string]any{
				"items":      items,
				"pagination": map[string]any{"max_page": 1},
			})
			return jsonResp(200, string(body)), nil
		}),
	}
	billingClient := billing.New(env)

	oid := bson.NewObjectID()
	parsed := parseBillingUser(bson.M{
		"_id":                  oid,
		"plan_tier":            "pro",
		"polar_sh_customer_id": "cust-downgrade",
		"polar_plan_event_key": "polar-webhook:1",
	})
	if parsed.ExternalID != oid.Hex() || parsed.PlanEventKey != "polar-webhook:1" {
		t.Fatalf("unexpected parsed billing user: %+v", parsed)
	}

	lookup := &fakeUserLookup{
		users: map[string]billing.User{
			"ch-pastdue":   {ExternalID: "mongo-1", CustomerID: "cust-1", PlanTier: billing.Free},
			"ch-downgrade": {CustomerID: "cust-downgrade", PlanTier: billing.Pro, PlanEventKey: "polar-webhook:1"},
			"ch-429":       {CustomerID: "cust-429", PlanTier: billing.Pro},
			"ch-503":       {CustomerID: "cust-503", PlanTier: billing.Pro},
		},
	}

	// Unknown channel resolves to free without hitting Polar.
	tier, err := ResolveChannelRetentionTier(context.Background(), lookup, billingClient, "ch-unknown", now)
	if err != nil || tier != billing.Free {
		t.Fatalf("unknown channel: tier=%q err=%v", tier, err)
	}

	// Past-due subscription keeps pro even while plan_tier is free.
	tier, err = ResolveChannelRetentionTier(context.Background(), lookup, billingClient, "ch-pastdue", now)
	if err != nil || tier != billing.Pro {
		t.Fatalf("past_due channel: tier=%q err=%v", tier, err)
	}

	// Polar-set stale pro plan cannot override live premium subscription.
	tier, err = ResolveChannelRetentionTier(context.Background(), lookup, billingClient, "ch-downgrade", now)
	if err != nil || tier != billing.Premium {
		t.Fatalf("downgraded channel: tier=%q err=%v", tier, err)
	}

	// Polar 429 skips channel without touching Qdrant and sets RateLimited=true.
	qdrantTouched := false
	q := &fakeQdrant{
		countFn:  func(context.Context, string, qdrant.CountRequest) (int64, error) { qdrantTouched = true; return 5, nil },
		deleteFn: func(context.Context, string, qdrant.DeleteRequest, bool) error { qdrantTouched = true; return nil },
	}
	resolve := func(ctx context.Context, ch string, at time.Time) (string, error) {
		return ResolveChannelRetentionTier(ctx, lookup, billingClient, ch, at)
	}
	out429 := ProcessRetentionChannel(context.Background(), q, "ch-429", now, resolve)
	if out429.Result != nil || !out429.RateLimited || !strings.HasPrefix(out429.Skipped, "tier: ") || qdrantTouched {
		t.Fatalf("429 must skip without touching Qdrant: out=%+v touched=%v", out429, qdrantTouched)
	}

	// Polar 503 never falls back to free and never touches Qdrant.
	out503 := ProcessRetentionChannel(context.Background(), q, "ch-503", now, resolve)
	if out503.Result != nil || out503.RateLimited || !strings.HasPrefix(out503.Skipped, "tier: ") || qdrantTouched {
		t.Fatalf("503 must skip without touching Qdrant: out=%+v touched=%v", out503, qdrantTouched)
	}
}

func TestRunnerPassesHealthCompletionAndRetries(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 59, 0, 0, time.UTC)
	clock := &fixedClock{now: now}
	env := &core.Env{Clock: clock}

	// Disabled worker exits cleanly without touching dependencies.
	disabledEnv := &core.Env{Vars: core.MapVars{"CHAT_LOG_RETENTION_ENABLED": "false"}, Clock: clock}
	if err := Run(context.Background(), disabledEnv); err != nil {
		t.Fatalf("disabled Run failed: %v", err)
	}

	// Already completed today -> waits until midnight; health reports next_run_in_seconds.
	state := &fakeRunState{completed: "2026-12-17"}
	var deletedChannels []string
	listFails := true
	q := &fakeQdrant{
		facetFn: func(_ context.Context, _ string, _ qdrant.FacetRequest) (qdrant.FacetResult, error) {
			if listFails {
				listFails = false
				return qdrant.FacetResult{}, &qdrant.HTTPError{Status: 503}
			}
			return qdrant.FacetResult{Hits: []qdrant.FacetHit{
				{Value: "ch-empty", Count: 1},
				{Value: "ch-old", Count: 4},
			}}, nil
		},
		countFn: func(_ context.Context, _ string, req qdrant.CountRequest) (int64, error) {
			if req.Filter.Must[0].Match.Value == "ch-empty" {
				return 0, nil
			}
			return 4, nil
		},
		deleteFn: func(_ context.Context, _ string, req qdrant.DeleteRequest, wait bool) error {
			if !wait {
				t.Error("expected wait=true on Qdrant delete")
			}
			deletedChannels = append(deletedChannels, req.Filter.Must[0].Match.Value.(string))
			return nil
		},
	}

	resolve := func(_ context.Context, ch string, _ time.Time) (string, error) {
		if ch == "ch-old" {
			return billing.Premium, nil
		}
		return billing.Free, nil
	}

	r := newRunner(context.Background(), env, q, state, resolve, false)
	h, _ := r.health(context.Background())
	if h["pending_channels"] != 0 || h["next_run_in_seconds"] != int64(60) {
		t.Fatalf("unexpected idle health: %+v", h)
	}
	outIdle, err := r.pass(context.Background())
	if err != nil || outIdle.Events != 0 {
		t.Fatalf("expected idle pass, out=%+v err=%v", outIdle, err)
	}
	if d := r.delay(&outIdle); d != 60*time.Second {
		t.Fatalf("expected 60s idle wait, got %v", d)
	}

	// Advance to midnight: first listing fails (503) -> pass aborts, delay(nil)=60s, attempt recorded once.
	clock.now = time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	if _, err := r.pass(context.Background()); err == nil {
		t.Fatal("expected aborted pass on Qdrant 503 listing")
	}
	if d := r.delay(nil); d != retryDelay {
		t.Fatalf("expected retryDelay 60s on aborted pass, got %v", d)
	}
	if state.recordCalls != 1 {
		t.Fatalf("expected 1 attempt recorded, got %d", state.recordCalls)
	}

	// Retry listing succeeds and processes ch-empty (0 deleted -> Delete not called); ch-old remains queued.
	out1, err := r.pass(context.Background())
	if err != nil || out1.Events != 1 || out1.Failed || !out1.Ready {
		t.Fatalf("unexpected pass 1 outcome: %+v err=%v", out1, err)
	}
	if state.recordCalls != 1 {
		t.Fatalf("attempt must not be double-recorded on retry for same day: %d", state.recordCalls)
	}
	if r.delay(&out1) != 0 {
		t.Fatalf("expected 0 delay while channels remain, got %v", r.delay(&out1))
	}
	hMid, _ := r.health(context.Background())
	if hMid["pending_channels"] != 1 || hMid["next_run_in_seconds"] != int64(0) {
		t.Fatalf("unexpected mid-run health: %+v", hMid)
	}

	// Pass 2 processes ch-old (4 deleted -> Delete called), finishes run, marks 2026-12-18 completed.
	out2, err := r.pass(context.Background())
	if err != nil || out2.Events != 1 || out2.Failed {
		t.Fatalf("unexpected pass 2 outcome: %+v err=%v", out2, err)
	}
	if !slices.Equal(deletedChannels, []string{"ch-old"}) {
		t.Fatalf("expected Delete only for ch-old, got %v", deletedChannels)
	}
	if state.completed != "2026-12-18" || state.markCalls != 1 {
		t.Fatalf("expected run marked completed for 2026-12-18, got completed=%q calls=%d", state.completed, state.markCalls)
	}

	// Partial failure with 429 rate-limit must pause 60s and must NOT mark run completed.
	state2 := &fakeRunState{}
	q2 := &fakeQdrant{
		facetFn: func(_ context.Context, _ string, _ qdrant.FacetRequest) (qdrant.FacetResult, error) {
			return qdrant.FacetResult{Hits: []qdrant.FacetHit{{Value: "ch-1", Count: 1}, {Value: "ch-2", Count: 1}}}, nil
		},
		countFn:  func(context.Context, string, qdrant.CountRequest) (int64, error) { return 0, nil },
		deleteFn: func(context.Context, string, qdrant.DeleteRequest, bool) error { return nil },
	}
	resolve429 := func(_ context.Context, ch string, _ time.Time) (string, error) {
		if ch == "ch-1" {
			return "", &billing.HTTPError{Status: 429}
		}
		return billing.Free, nil
	}
	r2 := newRunner(context.Background(), env, q2, state2, resolve429, false) // catch-up triggers immediately
	p1, err := r2.pass(context.Background())
	if err != nil || !p1.Failed || p1.Events != 1 {
		t.Fatalf("expected partial failure on 429 channel, got %+v err=%v", p1, err)
	}
	if d := r2.delay(&p1); d != retryDelay {
		t.Fatalf("expected 60s backoff after Polar 429, got %v", d)
	}
	p2, err := r2.pass(context.Background())
	if err != nil || p2.Failed || p2.Events != 1 {
		t.Fatalf("expected ch-2 to succeed, got %+v err=%v", p2, err)
	}
	if state2.completed != "" || state2.markCalls != 0 {
		t.Fatalf("run with skipped channel must NOT be marked completed: completed=%q", state2.completed)
	}

	// Catch-up respects MaxRunsPerDay and Redis read errors.
	stateMaxed := &fakeRunState{attempts: map[string]int{"2026-12-18": MaxRunsPerDay}}
	rMaxed := newRunner(context.Background(), env, q2, stateMaxed, resolve, false)
	if !rMaxed.nextRunAt.Equal(shared.NextUTCMidnight(clock.now)) {
		t.Fatalf("expected no catch-up when attempts >= MaxRunsPerDay, got %s", rMaxed.nextRunAt)
	}
	stateErr := &fakeRunState{readErr: errors.New("redis down")}
	rErr := newRunner(context.Background(), env, q2, stateErr, resolve, false)
	if !rErr.nextRunAt.Equal(shared.NextUTCMidnight(clock.now)) {
		t.Fatalf("expected midnight wait when Redis state unreadable, got %s", rErr.nextRunAt)
	}
}
