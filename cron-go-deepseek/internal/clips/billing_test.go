package clips

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type fakeCreditCache struct {
	values     map[string]string
	evalResult any
	evalErr    error
	evalCalls  []fakeEvalCall
	exists     map[string]int64
	existsErr  error
	getErr     error
}

type fakeEvalCall struct {
	script string
	keys   []string
	args   []any
}

func newFakeCreditCache() *fakeCreditCache {
	return &fakeCreditCache{values: map[string]string{}, evalResult: int64(1), exists: map[string]int64{}}
}

func (c *fakeCreditCache) Get(ctx context.Context, key string) (string, error) {
	if c.getErr != nil {
		return "", c.getErr
	}
	return c.values[key], nil
}

func (c *fakeCreditCache) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	c.evalCalls = append(c.evalCalls, fakeEvalCall{script: script, keys: append([]string(nil), keys...), args: append([]any(nil), args...)})
	return c.evalResult, c.evalErr
}

func (c *fakeCreditCache) Exists(ctx context.Context, key string) (int64, error) {
	if c.existsErr != nil {
		return 0, c.existsErr
	}
	return c.exists[key], nil
}

type fakeCreditsGetter struct {
	data  AiCreditsData
	err   error
	calls []string
}

func (f *fakeCreditsGetter) GetAiCredits(ctx context.Context, user *User, channelID string) (AiCreditsData, error) {
	f.calls = append(f.calls, channelID)
	return f.data, f.err
}

type fakePolar struct {
	delivery platform.Delivery
	err      error
	usages   []platform.AIUsage
}

func (f *fakePolar) SendAIUsage(ctx context.Context, usage platform.AIUsage) (platform.Delivery, error) {
	f.usages = append(f.usages, usage)
	return f.delivery, f.err
}

func (f *fakePolar) FlushAIUsage(ctx context.Context, channelID string) (platform.Delivery, error) {
	return platform.Delivery{}, nil
}

func (f *fakePolar) RetentionTier(ctx context.Context, channelID string) (string, error) {
	return "free", nil
}

func TestBuildAiCreditsDataFromMeter(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	withPack := BuildAiCreditsDataFromMeter(map[string]any{
		"meter_id": AICreditsMeterID, "consumed_units": 500.0, "credited_units": 1000.0,
	}, false, "free", now)
	if withPack.Version != 3 || withPack.Used != 500 || withPack.Limit != 26000 || withPack.Balance != 25500 ||
		!withPack.HasCreditPack || withPack.Status != "available" || !withPack.Available || withPack.UpdatedAt != "2026-12-17T01:02:03.000Z" {
		t.Fatalf("with pack = %#v", withPack)
	}
	exhausted := BuildAiCreditsDataFromMeter(map[string]any{
		"consumed_units": 30000.0,
	}, true, "free", now)
	if exhausted.Used != 30000 || exhausted.Limit != 25000 || exhausted.Status != "exhausted" || exhausted.HasCreditPack {
		t.Fatalf("exhausted = %#v", exhausted)
	}
	positiveBalance := BuildAiCreditsDataFromMeter(map[string]any{
		"consumed_units": 100.0, "balance": 900.0,
	}, true, "free", now)
	if positiveBalance.Limit != 25000 || positiveBalance.Balance != 24900 || positiveBalance.Status != "available" {
		t.Fatalf("positive balance = %#v", positiveBalance)
	}
	noMeter := BuildAiCreditsDataFromMeter(nil, false, "pro", now)
	if noMeter.Limit != 800000 || noMeter.Balance != 800000 || noMeter.Used != 0 || noMeter.Status != "available" {
		t.Fatalf("no meter = %#v", noMeter)
	}
	if !IncludesPolarPlanCredits(nil) {
		t.Fatal("missing subscriptions should include plan credits")
	}
	if !IncludesPolarPlanCredits([]any{map[string]any{"product_id": "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"}}) {
		t.Fatal("premium product should include plan credits")
	}
	if IncludesPolarPlanCredits([]any{map[string]any{"product_id": "other"}}) {
		t.Fatal("unknown product should not include plan credits")
	}
}

func TestGetAiCreditsUsesFencedCachedSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	cache := newFakeCreditCache()
	cacheKey := "twitch:channel:ai:credits"
	cache.values[cacheKey] = `{"version":3,"limit":9999,"used":0,"balance":9999,"available":true,"status":"available","__polar_plan_version":"v1"}`
	reader := &CreditReader{
		Cache: cache,
		Clock: newFakeClock(now),
		GetCurrentPlan: func(ctx context.Context, channelID, customerID string) (*User, error) {
			t.Fatal("cached snapshot must not fetch current plan")
			return nil, nil
		},
		GetState: func(ctx context.Context, customerID string) (map[string]any, error) {
			t.Fatal("cached snapshot must not fetch Polar state")
			return nil, nil
		},
	}
	payload, err := reader.GetAiCredits(context.Background(), &User{PolarCustomerID: "cust", PlanTier: "free"}, "channel")
	if err != nil {
		t.Fatal(err)
	}
	if payload.Balance != 9999 || payload.Limit != 9999 || !payload.Available || payload.Status != "available" ||
		payload.MeterID != AICreditsMeterID || payload.UpdatedAt != "2026-12-17T01:02:03.000Z" {
		t.Fatalf("cached payload = %#v", payload)
	}
	if len(cache.evalCalls) != 1 {
		t.Fatalf("eval calls = %d", len(cache.evalCalls))
	}
	call := cache.evalCalls[0]
	if call.script != AcceptPlanCreditsLua || len(call.keys) != 4 ||
		call.keys[3] != "twitch:channel:ai:credits:plan-version" ||
		call.args[0] != "v1" || call.args[1] != cache.values[cacheKey] || call.args[2] != "read" ||
		call.args[3] != "0" || call.args[4] != "300" {
		t.Fatalf("eval call = %#v", call)
	}
	if cache.values[cacheKey] != `{"version":3,"limit":9999,"used":0,"balance":9999,"available":true,"status":"available","__polar_plan_version":"v1"}` {
		t.Fatal("cached raw modified")
	}
	// Malformed cache falls through to Polar fetch; a missing customer returns plan fallback.
	cache.values[cacheKey] = "{"
	reader2 := &CreditReader{Cache: cache, Clock: newFakeClock(now)}
	fallback, err := reader2.GetAiCredits(context.Background(), &User{PlanTier: "premium"}, "channel")
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Available || fallback.Status != "unavailable" || fallback.Limit != AICreditsPremiumLimit || fallback.Balance != AICreditsPremiumLimit {
		t.Fatalf("no customer fallback = %#v", fallback)
	}
}

func TestGetAiCreditsFenceAndFetchAndOutageFallback(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	cache := newFakeCreditCache()
	cache.values["twitch:channel:ai:credits:plan-version"] = "0000000000002:key"
	reader := &CreditReader{
		Cache: cache,
		Clock: newFakeClock(now),
		GetCurrentPlan: func(ctx context.Context, channelID, customerID string) (*User, error) {
			if channelID != "channel" || customerID != "cust" {
				t.Fatalf("plan lookup args = %q %q", channelID, customerID)
			}
			at := time.UnixMilli(1).UTC()
			return &User{PolarCustomerID: "cust", PlanTier: "pro", PlanEventAt: &at, PlanEventKey: "key"}, nil
		},
	}
	payload, err := reader.GetAiCredits(context.Background(), &User{PolarCustomerID: "cust", PlanTier: "pro"}, "channel")
	if err != nil {
		t.Fatal(err)
	}
	if payload.Available || payload.Status != "unavailable" || payload.Balance != 0 {
		t.Fatalf("fence mismatch payload = %#v", payload)
	}

	// Successful Polar fetch writes the fenced payload and caches it.
	cache2 := newFakeCreditCache()
	reader2 := &CreditReader{
		Cache: cache2,
		Clock: newFakeClock(now),
		GetCurrentPlan: func(ctx context.Context, channelID, customerID string) (*User, error) {
			t.Fatal("no fence should not fetch current plan")
			return nil, nil
		},
		GetState: func(ctx context.Context, customerID string) (map[string]any, error) {
			if customerID != "cust" {
				t.Fatalf("customerID = %q", customerID)
			}
			return map[string]any{
				"active_meters": []any{map[string]any{
					"meter_id": AICreditsMeterID, "limit": 50000.0, "consumed_units": 100.0, "credited_units": 0.0,
				}},
				"active_subscriptions": []any{map[string]any{"product_id": "fccf0669-adab-447d-89c8-d77d8b83bea5"}},
			}, nil
		},
	}
	live, err := reader2.GetAiCredits(context.Background(), &User{PolarCustomerID: "cust", PlanTier: "premium"}, "channel")
	if err != nil {
		t.Fatal(err)
	}
	if live.Used != 100 || live.Limit != 200000 || live.Balance != 199900 || !live.Available || live.Status != "available" {
		t.Fatalf("live payload = %#v", live)
	}
	if len(cache2.evalCalls) != 1 || cache2.evalCalls[0].args[2] != "write" {
		t.Fatalf("write eval = %#v", cache2.evalCalls)
	}
	raw := cache2.evalCalls[0].args[1].(string)
	var stored map[string]any
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	if stored["version"] != 3.0 || stored["used"] != 100.0 || stored["__polar_plan_version"] != "" {
		t.Fatalf("stored payload = %#v", stored)
	}

	// Polar failure with no fence returns the plan-limit exhaustion fallback.
	cache3 := newFakeCreditCache()
	cache3.exists["twitch:channel:ai:exhaust"] = 1
	reader3 := &CreditReader{
		Cache: cache3,
		Clock: newFakeClock(now),
		GetState: func(ctx context.Context, customerID string) (map[string]any, error) {
			return nil, errors.New("polar down")
		},
		Log: &testLogger{},
	}
	fallback, err := reader3.GetAiCredits(context.Background(), &User{PolarCustomerID: "cust", PlanTier: "pro"}, "channel")
	if err != nil {
		t.Fatal(err)
	}
	if !fallback.Available || fallback.Status != "exhausted" || fallback.Used != AICreditsProLimit ||
		fallback.Balance != 0 || fallback.Limit != AICreditsProLimit {
		t.Fatalf("outage fallback = %#v", fallback)
	}
}

func TestBillingCreditsAvailabilityAndChargeEvent(t *testing.T) {
	credits := &fakeCreditsGetter{data: AiCreditsData{Balance: 100}}
	polar := &fakePolar{delivery: platform.Delivery{Recorded: true}}
	service := NewBillingService(credits, polar)
	user := &User{PolarCustomerID: "cust"}
	if err := service.EnsureCreditsAvailable(context.Background(), user, "channel", 200); err == nil ||
		err.Error() != "Not enough AI credits. Required 200, available 100." {
		t.Fatalf("insufficient error = %v", err)
	}
	if len(credits.calls) != 1 || credits.calls[0] != "channel" {
		t.Fatalf("credit calls = %#v", credits.calls)
	}
	credits.data = AiCreditsData{Balance: 5000}
	noCustomer := &User{}
	if err := service.EnsureCreditsAvailable(context.Background(), noCustomer, "channel", 100); err == nil ||
		err.Error() != "A billing customer is required to charge clip recommendation credits." {
		t.Fatalf("customer error = %v", err)
	}
	if err := service.ChargeCredits(context.Background(), user, "channel", 2750,
		"vod_clip_recommendation", "clip-recommendation-charge:queue-job", false); err != nil {
		t.Fatal(err)
	}
	if len(polar.usages) != 1 {
		t.Fatalf("polar usages = %#v", polar.usages)
	}
	usage := polar.usages[0]
	if usage.CustomerID != "cust" || usage.ChannelID != "channel" || usage.EntryID != "clip-recommendation-charge:queue-job" ||
		usage.Reason != "vod_clip_recommendation" || usage.Credits != 2750 || usage.ProviderCostUSD != nil || usage.LLM != nil ||
		usage.Mode != "immediate" {
		t.Fatalf("usage event = %#v", usage)
	}
	if usage.Usage["category"] != "clip_recommendation" || usage.Usage["operation"] != "analyze_vod" ||
		usage.Usage["source"] != "clip_recommendation" || usage.Usage["provider"] != "openrouter" ||
		usage.Usage["resourceType"] != "vod_analysis" || usage.Usage["resourceId"] != "clip-recommendation-charge:queue-job" ||
		usage.Usage["requestId"] != "clip-recommendation-charge:queue-job" {
		t.Fatalf("usage metadata = %#v", usage.Usage)
	}
	polar.delivery = platform.Delivery{Recorded: false}
	if err := service.ChargeCredits(context.Background(), user, "channel", 2750, "vod_clip_recommendation", "id", false); err == nil ||
		!strings.Contains(err.Error(), "Failed to charge AI credits") {
		t.Fatalf("unrecorded delivery error = %v", err)
	}
	polar.delivery = platform.Delivery{Recorded: true}
	polar.err = errors.New("polar down")
	if err := service.ChargeCredits(context.Background(), user, "channel", 2750, "vod_clip_recommendation", "id", false); err == nil ||
		!strings.Contains(err.Error(), "polar down") {
		t.Fatalf("polar error = %v", err)
	}
}

func TestBillingChargeRetriesUseImmediateIdempotentEntry(t *testing.T) {
	credits := &fakeCreditsGetter{data: AiCreditsData{Balance: 10000}}
	polar := &fakePolar{delivery: platform.Delivery{Message: "PolarSH ingest incomplete"}}
	service := NewBillingService(credits, polar)
	user := &User{PolarCustomerID: "cust"}
	externalID := "clip-recommendation-charge:queue-job-ñ😀"
	if err := service.ChargeCredits(context.Background(), user, "channel-ñ", 2750,
		"vod_clip_recommendation", externalID, false); err == nil || err.Error() != "PolarSH ingest incomplete" {
		t.Fatalf("first failed charge = %v", err)
	}
	polar.delivery = platform.Delivery{Recorded: true}
	if err := service.ChargeCredits(context.Background(), user, "channel-ñ", 2750,
		"vod_clip_recommendation", externalID, false); err != nil {
		t.Fatal(err)
	}
	if len(polar.usages) != 2 {
		t.Fatalf("usages = %d", len(polar.usages))
	}
	for _, usage := range polar.usages {
		if usage.Mode != "immediate" || usage.EntryID != externalID || usage.CustomerID != "cust" ||
			usage.ChannelID != "channel-ñ" || usage.Credits != 2750 {
			t.Fatalf("retry usage = %#v", usage)
		}
	}
	if len(credits.calls) != 0 {
		t.Fatalf("fixed-price charge must not perform balance reads: %#v", credits.calls)
	}
}

func TestBillingChargeCreditsImmediateFixedPriceFractionalIntegerAndInvalid(t *testing.T) {
	price := func(value float64) *float64 { return &value }
	for _, tc := range []struct {
		name       string
		credits    float64
		wantBilled int64
		wantPrice  *float64
		invalid    bool
	}{
		{name: "fractional legacy", credits: 2750.5, wantBilled: 2751, wantPrice: price(2.7505)},
		{name: "integer multiple of 50", credits: 2750, wantBilled: 2750, wantPrice: price(2.75)},
		{name: "NaN", credits: math.NaN(), invalid: true},
		{name: "positive infinity", credits: math.Inf(1), invalid: true},
		{name: "negative infinity", credits: math.Inf(-1), invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credits := &fakeCreditsGetter{data: AiCreditsData{Balance: 5000}}
			polar := &fakePolar{delivery: platform.Delivery{Recorded: true}}
			service := NewBillingService(credits, polar)
			user := &User{PolarCustomerID: "cust"}
			if err := service.ChargeCredits(context.Background(), user, "channel-ñ",
				tc.credits, "vod_clip_recommendation", "entry-é🎮", false); err != nil {
				t.Fatal(err)
			}
			if len(polar.usages) != 1 || len(credits.calls) != 0 {
				t.Fatalf("usages=%d credit calls=%v", len(polar.usages), credits.calls)
			}
			usage := polar.usages[0]
			if usage.Mode != "immediate" || usage.ProviderCostUSD != nil || usage.LLM != nil ||
				usage.Characters != nil || usage.EntryID != "entry-é🎮" || usage.ChannelID != "channel-ñ" {
				t.Fatalf("usage event = %#v", usage)
			}
			if tc.invalid {
				if usage.FixedPriceCents != nil {
					t.Fatalf("non-finite credits must keep the integer fallback: %#v", usage.FixedPriceCents)
				}
				return
			}
			if usage.Credits != tc.wantBilled {
				t.Fatalf("billed credits = %d, want %d", usage.Credits, tc.wantBilled)
			}
			if usage.FixedPriceCents == nil || *usage.FixedPriceCents != *tc.wantPrice {
				t.Fatalf("fixed price cents = %v, want %v", usage.FixedPriceCents, *tc.wantPrice)
			}
		})
	}
}
