package moderation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
)

const testMeterID = billing.AICreditsMeterID

func TestBuildAICreditsDataFromMeter(t *testing.T) {
	nowText := "2026-12-17T12:00:00.000Z"
	base := BuildAICreditsDataFromMeter(map[string]any{
		"meter_id": testMeterID, "limit": 1000, "consumed_units": 120, "credited_units": 0, "balance": 0,
	}, "free", nowText)
	if base.Version != 3 || base.Used != 120 || base.Limit != 25000 || base.Balance != 24880 ||
		!base.Available || base.Status != "available" || base.HasCreditPack || base.MeterID != testMeterID || base.UpdatedAt != nowText {
		t.Fatalf("base = %+v", base)
	}
	pack := BuildAICreditsDataFromMeter(map[string]any{
		"limit": 0, "consumed_units": 0, "credited_units": 40000, "balance": 40000, "includesPlanCredits": false,
	}, "free", nowText)
	if pack.Used != 0 || pack.Limit != 65000 || pack.Balance != 65000 || !pack.HasCreditPack || pack.Status != "available" {
		t.Fatalf("pack = %+v", pack)
	}
	withPlan := BuildAICreditsDataFromMeter(map[string]any{
		"limit": 0, "consumed_units": 0, "credited_units": 1000, "balance": 1000, "includesPlanCredits": true,
	}, "free", nowText)
	if withPlan.Limit != 25000 || withPlan.Balance != 25000 || withPlan.HasCreditPack {
		t.Fatalf("with plan credits = %+v", withPlan)
	}
	negativeBalance := BuildAICreditsDataFromMeter(map[string]any{
		"limit": 500, "consumed_units": "abc", "balance": -40,
	}, "premium", nowText)
	if negativeBalance.Used != 40 || negativeBalance.Limit != 200000 || negativeBalance.Balance != 199960 || negativeBalance.Status != "available" {
		t.Fatalf("negative balance = %+v", negativeBalance)
	}
	exhausted := BuildAICreditsDataFromMeter(map[string]any{
		"limit": 0, "consumed_units": 25000, "balance": 0,
	}, "free", nowText)
	if exhausted.Used != 25000 || exhausted.Limit != 25000 || exhausted.Balance != 0 || exhausted.Status != "exhausted" || !exhausted.Available {
		t.Fatalf("exhausted = %+v", exhausted)
	}
	pro := BuildAICreditsDataFromMeter(nil, "pro", nowText)
	if pro.Limit != 800000 || pro.Balance != 800000 || pro.Status != "available" || pro.HasCreditPack {
		t.Fatalf("pro no meter = %+v", pro)
	}
}

func TestIsAICreditsExhaustedSyncsFlags(t *testing.T) {
	cache := newFakeRedis()
	cache.values["twitch:ch:ai:exhaust"] = "true"
	if got, err := IsAICreditsExhausted(context.Background(), cache, "ch"); err != nil || !got {
		t.Fatalf("canonical flag = %v, %v", got, err)
	}
	if cache.values["ch:ai:exhaust"] != "true" {
		t.Fatal("legacy exhaustion flag not synced")
	}
	cache = newFakeRedis()
	cache.values[creditsCacheKey("ch")] = `{"version":3,"used":10,"limit":100,"balance":0,"available":true,"status":"exhausted"}`
	if got, err := IsAICreditsExhausted(context.Background(), cache, "ch"); err != nil || !got {
		t.Fatalf("cached exhausted = %v, %v", got, err)
	}
	if cache.values["twitch:ch:ai:exhaust"] != "true" || cache.values["ch:ai:exhaust"] != "true" {
		t.Fatal("cached exhaustion flags not synced")
	}
	cache = newFakeRedis()
	cache.values[creditsCacheKey("ch")] = `{"version":3,"used":100,"limit":100,"balance":0,"available":true,"status":"available"}`
	if got, err := IsAICreditsExhausted(context.Background(), cache, "ch"); err != nil || !got {
		t.Fatalf("zero balance = %v, %v", got, err)
	}
	cache = newFakeRedis()
	cache.values[creditsCacheKey("ch")] = `{"version":3,"used":0,"limit":100,"balance":90,"available":true,"status":"available"}`
	if got, err := IsAICreditsExhausted(context.Background(), cache, "ch"); err != nil || got {
		t.Fatalf("available cached = %v, %v", got, err)
	}
	if len(cache.setCalls) != 0 {
		t.Fatalf("available cache wrote flags: %v", cache.setCalls)
	}
	cache = newFakeRedis()
	cache.values[creditsCacheKey("ch")] = `not-json`
	if got, err := IsAICreditsExhausted(context.Background(), cache, "ch"); err != nil || got {
		t.Fatalf("bad cached JSON = %v, %v", got, err)
	}
	cache = newFakeRedis()
	cache.getErr = errors.New("redis down")
	if _, err := IsAICreditsExhausted(context.Background(), cache, "ch"); err == nil {
		t.Fatal("redis error was swallowed")
	}
	if got, err := IsAICreditsExhausted(context.Background(), nil, ""); err != nil || got {
		t.Fatalf("empty channel = %v, %v", got, err)
	}
}

func TestGetAICreditsCacheAndPlanFence(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	cache := newFakeRedis()
	stateCalls := 0
	deps := CreditReaderDeps{
		Cache: cache,
		Now:   func() time.Time { return now },
		GetState: func(context.Context, string) (map[string]any, error) {
			stateCalls++
			return map[string]any{
				"active_meters": []any{map[string]any{
					"meter_id": testMeterID, "limit": 500, "consumed_units": 120, "credited_units": 0, "balance": 0,
				}},
				"active_subscriptions": nil,
			}, nil
		},
		GetCurrentPlan: func(context.Context, string, string) (*PlanRecord, error) {
			return nil, errors.New("should not read plan without fence")
		},
	}
	owner := PlanRecord{PlanTier: "premium", PolarSHCustomerID: "cust-1"}
	result, err := GetAICredits(ctx, deps, owner, "ch-é", true)
	if err != nil {
		t.Fatalf("GetAICredits error: %v", err)
	}
	if stateCalls != 1 || !result.Available || result.Status != "available" || result.Used != 120 || result.Limit != 200000 || result.Balance != 199880 {
		t.Fatalf("result = %+v, stateCalls=%d", result, stateCalls)
	}
	if len(cache.evalCalls) != 1 {
		t.Fatalf("eval calls = %d", len(cache.evalCalls))
	}
	call := cache.evalCalls[0]
	if call.script != acceptPlanCreditsScript || len(call.keys) != 4 ||
		call.keys[0] != "twitch:ch-é:ai:credits" || call.keys[1] != "twitch:ch-é:ai:exhaust" ||
		call.keys[2] != "ch-é:ai:exhaust" || call.keys[3] != "twitch:ch-é:ai:credits:plan-version" {
		t.Fatalf("accept keys = %#v", call.keys)
	}
	if call.args[0] != "" || call.args[2] != "write" || call.args[3] != "0" || call.args[4] != "300" {
		t.Fatalf("accept args = %#v", call.args)
	}
	raw, _ := call.args[1].(string)
	if !strings.Contains(raw, `"__polar_plan_version":""`) || !strings.Contains(raw, `"balance":199880`) {
		t.Fatalf("written cache raw = %s", raw)
	}
	if result.UpdatedAt != "2026-12-17T12:00:00.000Z" {
		t.Fatalf("updatedAt = %q", result.UpdatedAt)
	}

	cachedCache := newFakeRedis()
	cachedRaw := `{"version":3,"used":10,"limit":100,"balance":90,"meterId":"5103e79b-fd74-4ba8-a287-f95574f9addf","updatedAt":"2026-12-17T00:00:00.000Z","available":true,"status":"available","__polar_plan_version":"0000000000001:k"}`
	cachedCache.values[creditsCacheKey("ch")] = cachedRaw
	cachedCalls := 0
	cachedResult, err := GetAICredits(ctx, CreditReaderDeps{
		Cache: cachedCache,
		Now:   func() time.Time { return now },
		GetState: func(context.Context, string) (map[string]any, error) {
			cachedCalls++
			return map[string]any{}, nil
		},
	}, owner, "ch", true)
	if err != nil || cachedCalls != 0 || !cachedResult.Available || cachedResult.Status != "available" || cachedResult.Used != 10 || cachedResult.Balance != 90 {
		t.Fatalf("cached result = %+v calls=%d err=%v", cachedResult, cachedCalls, err)
	}
	if len(cachedCache.evalCalls) != 1 || cachedCache.evalCalls[0].args[2] != "read" || cachedCache.evalCalls[0].args[0] != "0000000000001:k" {
		t.Fatalf("read accept = %#v", cachedCache.evalCalls)
	}

	mismatch := newFakeRedis()
	mismatch.values[creditsCacheKey("ch")] = cachedRaw
	mismatch.evalReply = int64(0)
	mismatchCalls := 0
	mismatchResult, err := GetAICredits(ctx, CreditReaderDeps{
		Cache: mismatch,
		Now:   func() time.Time { return now },
		GetState: func(context.Context, string) (map[string]any, error) {
			mismatchCalls++
			return map[string]any{}, nil
		},
	}, owner, "ch", true)
	if err != nil || mismatchCalls != 1 || mismatchResult.Available || mismatchResult.Status != "unavailable" || mismatchResult.Limit != 25000 {
		t.Fatalf("mismatch result = %+v calls=%d err=%v", mismatchResult, mismatchCalls, err)
	}

	fenceCache := newFakeRedis()
	fenceCache.values[planCacheFenceKey("ch")] = "0000000000002:k"
	fenceCalls := 0
	fenceResult, err := GetAICredits(ctx, CreditReaderDeps{
		Cache: fenceCache,
		Now:   func() time.Time { return now },
		GetCurrentPlan: func(context.Context, string, string) (*PlanRecord, error) {
			return &PlanRecord{PlanTier: "pro", PolarSHCustomerID: "cust", PolarPlanEventAt: time.UnixMilli(1).UTC(), PolarPlanEventKey: "k"}, nil
		},
		GetState: func(context.Context, string) (map[string]any, error) {
			fenceCalls++
			return map[string]any{}, nil
		},
	}, owner, "ch", true)
	if err != nil || fenceCalls != 0 || fenceResult.Status != "unavailable" || fenceResult.Limit != 25000 {
		t.Fatalf("stale fence = %+v calls=%d err=%v", fenceResult, fenceCalls, err)
	}

	noCustomer, err := GetAICredits(ctx, CreditReaderDeps{
		Cache: newFakeRedis(),
		Now:   func() time.Time { return now },
		GetState: func(context.Context, string) (map[string]any, error) {
			t.Fatal("should not read state without customer")
			return nil, nil
		},
	}, PlanRecord{PlanTier: "pro"}, "ch", true)
	if err != nil || noCustomer.Available || noCustomer.Status != "unavailable" || noCustomer.Limit != 800000 || noCustomer.Balance != 800000 || noCustomer.Used != 0 {
		t.Fatalf("no customer = %+v, %v", noCustomer, err)
	}

	verifyCache := newFakeRedis()
	verifyResult, err := GetAICredits(ctx, CreditReaderDeps{
		Cache: verifyCache,
		Now:   func() time.Time { return now },
		GetState: func(context.Context, string) (map[string]any, error) {
			return map[string]any{"active_meters": []any{}, "active_subscriptions": nil}, nil
		},
	}, owner, "ch", true)
	if err != nil || verifyResult.Available || verifyResult.Status != "unavailable" {
		t.Fatalf("verified missing meter = %+v, %v", verifyResult, err)
	}
	if len(verifyCache.evalCalls) != 1 || verifyCache.evalCalls[0].args[3] != "0" {
		t.Fatalf("verified write accept = %#v", verifyCache.evalCalls)
	}
}

func TestGetAICreditsProviderFailureFallback(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var logged error
	deps := CreditReaderDeps{
		Cache: newFakeRedis(),
		Now:   func() time.Time { return now },
		GetState: func(context.Context, string) (map[string]any, error) {
			return nil, errors.New("Polar down")
		},
		LogError: func(_ string, err error) { logged = err },
	}
	result, err := GetAICredits(ctx, deps, PlanRecord{PlanTier: "premium", PolarSHCustomerID: "cust"}, "ch", true)
	if err != nil {
		t.Fatalf("fallback error: %v", err)
	}
	if logged == nil || !strings.Contains(logged.Error(), "Polar down") {
		t.Fatalf("log error = %v", logged)
	}
	if result.Used != 0 || result.Limit != 200000 || result.Balance != 200000 || result.Available || result.Status != "unavailable" {
		t.Fatalf("fallback = %+v", result)
	}
	exhaustedCache := newFakeRedis()
	exhaustedCache.values["twitch:ch:ai:exhaust"] = "true"
	result, err = GetAICredits(ctx, CreditReaderDeps{
		Cache: exhaustedCache,
		Now:   func() time.Time { return now },
		GetState: func(context.Context, string) (map[string]any, error) {
			return nil, errors.New("Polar down")
		},
	}, PlanRecord{PlanTier: "premium", PolarSHCustomerID: "cust"}, "ch", true)
	if err != nil {
		t.Fatalf("exhausted fallback error: %v", err)
	}
	if result.Used != 200000 || result.Limit != 200000 || result.Balance != 0 || !result.Available || result.Status != "exhausted" {
		t.Fatalf("exhausted fallback = %+v", result)
	}
}

func TestPermitAndOffenseHelpers(t *testing.T) {
	if got := NormalizePermitLogin("  @Some_User "); got != "some_user" {
		t.Fatalf("NormalizePermitLogin = %q", got)
	}
	if got, msg := ParsePermitArgs(nil); msg != "" || got.HasLogin || got.Seconds != PermitDefaultSeconds {
		t.Fatalf("default permit = %+v %q", got, msg)
	}
	if got, msg := ParsePermitArgs([]string{"120"}); msg != "" || got.HasLogin || got.Seconds != 120 {
		t.Fatalf("duration permit = %+v %q", got, msg)
	}
	if got, msg := ParsePermitArgs([]string{"@Viewer", "30"}); msg != "" || !got.HasLogin || got.Login != "viewer" || got.Seconds != 30 {
		t.Fatalf("user permit = %+v %q", got, msg)
	}
	for _, args := range [][]string{{"0"}, {"601"}, {"user", "abc"}, {"a", "b", "c"}} {
		if _, msg := ParsePermitArgs(args); msg == "" {
			t.Fatalf("invalid permit args accepted: %v", args)
		}
	}
	if PermitUserKey("ch", "Viewer") != "moderation:ch:permit:user:viewer" || PermitChannelKey("ch") != "moderation:ch:permit:channel" {
		t.Fatal("permit keys")
	}
	cache := newFakeRedis()
	now := time.UnixMilli(1_700_000_000_000).UTC()
	if err := GrantPermit(context.Background(), cache, "ch", 60, "Viewer", now); err != nil {
		t.Fatalf("GrantPermit: %v", err)
	}
	if cache.values[PermitUserKey("ch", "viewer")] != "1700000060000" || cache.expires[PermitUserKey("ch", "viewer")] != time.Minute {
		t.Fatalf("permit storage = %+v", cache.values)
	}
	if active, err := HasActivePermit(context.Background(), cache, "ch", "viewer"); err != nil || !active {
		t.Fatalf("HasActivePermit = %v %v", active, err)
	}
	if active, err := HasActivePermit(context.Background(), cache, "ch", "other"); err != nil || active {
		t.Fatalf("other permit = %v %v", active, err)
	}
	if err := GrantPermit(context.Background(), cache, "ch", 30, "", now); err != nil {
		t.Fatalf("grant channel permit: %v", err)
	}
	if active, err := HasActivePermit(context.Background(), cache, "ch", "other"); err != nil || !active {
		t.Fatalf("channel permit = %v %v", active, err)
	}
	if OffenseKey("ch", "rule", "user") != "moderation:ch:offenses:rule:user" {
		t.Fatal("offense key")
	}
	offenseCache := newFakeRedis()
	first, err := RecordOffense(context.Background(), offenseCache, "ch", "rule", "user", 0.5, "")
	if err != nil || first != 1 || offenseCache.expires[OffenseKey("ch", "rule", "user")] != 60*time.Second {
		t.Fatalf("first offense = %d %v %+v", first, err, offenseCache.expires)
	}
	offenseCache.evalReply = int64(1)
	deduped, err := RecordOffense(context.Background(), offenseCache, "ch", "rule", "user", 3600, "dec-1")
	if err != nil || deduped != 1 {
		t.Fatalf("receipt offense = %d %v", deduped, err)
	}
	if got := ResolveOffenseStep(ModerationRule{FirstOffense: OffenseStep{Action: "warn"}, SecondOffense: OffenseStep{Action: "delete"}, ThirdOffense: OffenseStep{Action: "timeout"}}, 3); got.Action != "timeout" {
		t.Fatalf("offense step = %+v", got)
	}
}
