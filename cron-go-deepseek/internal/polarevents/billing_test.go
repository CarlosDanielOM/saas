package polarevents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

const testOwnerID = "0123456789abcdef01234567"

func testOwner(planTier string, accounts ...domain.PolarAccount) *domain.PolarOwner {
	return &domain.PolarOwner{
		ID:              testOwnerID,
		PolarCustomerID: "polar-customer",
		PlanTier:        planTier,
		Accounts:        accounts,
	}
}

func TestGetOwnerResolutionPinnedExternalAndLegacy(t *testing.T) {
	store := &fakePlanStore{owner: testOwner("premium"), ownerFound: true}
	client := New(nil)
	client.planStoreImpl = store
	event := domain.Envelope{
		OwnerUserID: "0123456789abcdef01234567",
		Subject:     &domain.Subject{Provider: "polar", Kind: "customer", ID: "polar-customer"},
		Metadata:    bson.M{},
	}
	owner, err := client.GetOwner(context.Background(), event)
	if err != nil || owner.ID != testOwnerID || len(store.findCustomerCalls) != 0 || len(store.ownerCalls) != 1 {
		t.Fatalf("pinned owner = %+v err=%v store=%+v", owner, err, store)
	}

	store = &fakePlanStore{ownerFound: false}
	client.planStoreImpl = store
	_, err = client.GetOwner(context.Background(), event)
	var prerequisite *domain.PrerequisiteMissingError
	if !errors.As(err, &prerequisite) || prerequisite.Prerequisite != "owner:Polar owner no longer exists" {
		t.Fatalf("missing owner error = %v", err)
	}

	// No pinned owner: direct customer link takes precedence.
	store = &fakePlanStore{
		findCustomerID:    "linked-owner",
		findCustomerFound: true,
		owner:             testOwner("premium"),
		ownerFound:        true,
	}
	client.planStoreImpl = store
	unpinned := event
	unpinned.OwnerUserID = ""
	if _, err := client.GetOwner(context.Background(), unpinned); err != nil {
		t.Fatalf("linked owner: %v", err)
	}
	if store.findCustomerCalls[0] != "polar-customer" || store.ownerCalls[0] != "linked-owner" {
		t.Fatalf("linked calls = %+v / %+v", store.findCustomerCalls, store.ownerCalls)
	}

	// Unresolved customer mapping is a repairable prerequisite.
	store = &fakePlanStore{}
	client.planStoreImpl = store
	_, err = client.GetOwner(context.Background(), unpinned)
	if !errors.As(err, &prerequisite) || prerequisite.Prerequisite != "owner:polar customer mapping unresolved" {
		t.Fatalf("unresolved error = %v", err)
	}
	nonCustomer := unpinned
	nonCustomer.Subject = &domain.Subject{Provider: "polar", Kind: "resource", ID: "resource"}
	if _, err := client.GetOwner(context.Background(), nonCustomer); err == nil {
		t.Fatal("non-customer subject resolved")
	}

	// Valid explicit external owner that conflicts with the subject does not
	// fall through to legacy Twitch metadata.
	externalEvent := unpinned
	externalEvent.Metadata = bson.M{"externalCustomerId": "abcdef0123456789abcdef01", "legacyTwitchChannelId": "old-channel"}
	store = &fakePlanStore{
		findLink:      &domain.PolarOwner{ID: "abcdef0123456789abcdef01", PolarCustomerID: "another-customer"},
		findLinkFound: true,
		owner:         testOwner("premium"),
		ownerFound:    true,
	}
	client.planStoreImpl = store
	if _, err := client.GetOwner(context.Background(), externalEvent); err == nil {
		t.Fatal("conflicting external owner resolved")
	}
	if len(store.findLinkCalls) != 1 || len(store.findLegacyCalls) != 0 {
		t.Fatalf("conflict calls = %+v legacy=%+v", store.findLinkCalls, store.findLegacyCalls)
	}

	// Missing valid explicit external owner also does not fall through.
	store = &fakePlanStore{findLinkFound: false, ownerFound: true, owner: testOwner("premium")}
	client.planStoreImpl = store
	if _, err := client.GetOwner(context.Background(), externalEvent); err == nil || len(store.findLegacyCalls) != 0 {
		t.Fatalf("missing external fallback: err=%v legacy=%+v", err, store.findLegacyCalls)
	}

	// External owner with empty or matching link resolves.
	store = &fakePlanStore{
		findLink:      &domain.PolarOwner{ID: "abcdef0123456789abcdef01", PolarCustomerID: "polar-customer"},
		findLinkFound: true,
		owner:         testOwner("premium"),
		ownerFound:    true,
	}
	client.planStoreImpl = store
	if owner, err := client.GetOwner(context.Background(), externalEvent); err != nil || owner.ID != testOwnerID {
		t.Fatalf("external owner = %+v err=%v", owner, err)
	}

	// Invalid external ID falls through to guarded legacy Twitch metadata.
	legacyEvent := unpinned
	legacyEvent.Metadata = bson.M{"externalCustomerId": "not-an-object-id", "legacyTwitchChannelId": "old-channel"}
	store = &fakePlanStore{findLegacyID: "legacy-owner", findLegacyFound: true, owner: testOwner("premium"), ownerFound: true}
	client.planStoreImpl = store
	if _, err := client.GetOwner(context.Background(), legacyEvent); err != nil {
		t.Fatalf("legacy owner: %v", err)
	}
	if len(store.findLegacyCalls) != 1 || store.findLegacyCalls[0].channelID != "old-channel" ||
		store.findLegacyCalls[0].subjectID != "polar-customer" || store.ownerCalls[0] != "legacy-owner" {
		t.Fatalf("legacy calls = %+v owner=%v", store.findLegacyCalls, store.ownerCalls)
	}
}

func TestWritePolarPlanFallbackCases(t *testing.T) {
	observed := testNow()
	until := observed.Add(24 * time.Hour)
	input := domain.PolarPlanWrite{
		OwnerID: testOwnerID, PinnedCustomerID: "polar-customer",
		PlanTier: "premium", PlanUntil: &until, ObservedAt: observed,
		EventKey: "event-1", Fingerprint: "fp", NeedsEffects: true,
	}
	newClient := func(store *fakePlanStore) *Client {
		client := New(nil)
		client.planStoreImpl = store
		return client
	}

	updated := &domain.PolarOwner{PlanTier: "premium", PlanEffectsPending: true}
	result, err := newClient(&fakePlanStore{project: updated, projectFound: true}).WritePolarPlan(context.Background(), input)
	if err != nil || !result.Applied || !result.EffectsPending {
		t.Fatalf("applied result = %+v err=%v", result, err)
	}

	store := &fakePlanStore{}
	_, err = newClient(store).WritePolarPlan(context.Background(), input)
	var prerequisite *domain.PrerequisiteMissingError
	if !errors.As(err, &prerequisite) ||
		prerequisite.Prerequisite != "owner:Polar owner disappeared or customer link changed before plan update" {
		t.Fatalf("missing fallback error = %v", err)
	}

	changed := testOwner("premium")
	changed.PolarCustomerID = "changed"
	_, err = newClient(&fakePlanStore{fallback: changed, fallbackFound: true}).WritePolarPlan(context.Background(), input)
	if !errors.As(err, &prerequisite) {
		t.Fatalf("changed link error = %v", err)
	}

	divergent := testOwner("free")
	_, err = newClient(&fakePlanStore{fallback: divergent, fallbackFound: true}).WritePolarPlan(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "retry fresh state") {
		t.Fatalf("divergent error = %v", err)
	}

	same := testOwner("premium")
	same.PlanTierUntil = &until
	result, err = newClient(&fakePlanStore{fallback: same, fallbackFound: true}).WritePolarPlan(context.Background(), input)
	if err != nil || result.Applied || result.EffectsPending {
		t.Fatalf("matched fallback result = %+v err=%v", result, err)
	}
	same.PlanEffectsPending = true
	_, err = newClient(&fakePlanStore{fallback: same, fallbackFound: true}).WritePolarPlan(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "retry fresh state") {
		t.Fatalf("pending fallback error = %v", err)
	}

	projectErr := errors.New("mongo unavailable")
	store = &fakePlanStore{projectErr: projectErr}
	if _, err := newClient(store).WritePolarPlan(context.Background(), input); err != projectErr {
		t.Fatalf("project error = %v", err)
	}
	if len(store.fallbackCalls) != 0 {
		t.Fatalf("fallback called after project error: %+v", store.fallbackCalls)
	}
}

func TestInvalidatePolarPlanCacheExactKeysAndScript(t *testing.T) {
	redisClient := &fakeRedis{}
	cache := &fakeCacheProvider{client: redisClient}
	client := New(testPolarEnv(nil, cache))
	version := "0000000000001:event-é😀"
	if err := client.InvalidatePolarPlanCache(context.Background(), "customer-ñ", []string{"twitch-1", "twitch-2"}, version); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	if !reflect.DeepEqual(cache.callers, []string{"PolarPlanProjection"}) {
		t.Fatalf("cache callers = %v", cache.callers)
	}
	if len(redisClient.evalCalls) != 2 || len(redisClient.delCalls) != 0 {
		t.Fatalf("eval=%d del=%v", len(redisClient.evalCalls), redisClient.delCalls)
	}
	sum := sha256.Sum256([]byte("customer-ñ"))
	billingContextKey := "billing:credit-packs:context:v1:" + hex.EncodeToString(sum[:])[:20]
	for index, account := range []string{"twitch-1", "twitch-2"} {
		call := redisClient.evalCalls[index]
		wantKeys := []string{
			"twitch:" + account + ":ai:credits:plan-version",
			"twitch:" + account + ":ai:credits",
			"accounts:twitch:" + account + ":data",
			"twitch:accounts",
			billingContextKey,
		}
		if !reflect.DeepEqual(call.Keys, wantKeys) || !reflect.DeepEqual(call.Args, []any{version}) {
			t.Fatalf("eval[%d] = %+v", index, call)
		}
		if call.Script != invalidatePlanCacheScript {
			t.Fatalf("script mismatch:\n%s", call.Script)
		}
		if !strings.Contains(call.Script, "previous > ARGV[1]") ||
			strings.Contains(call.Script, "'EX'") || strings.Contains(call.Script, "'PX'") {
			t.Fatalf("script contract mismatch")
		}
	}

	redisClient = &fakeRedis{}
	cache = &fakeCacheProvider{client: redisClient}
	client = New(testPolarEnv(nil, cache))
	if err := client.InvalidatePolarPlanCache(context.Background(), "customer-1", nil, "v"); err != nil {
		t.Fatalf("zero accounts: %v", err)
	}
	if len(redisClient.evalCalls) != 0 || len(redisClient.delCalls) != 1 {
		t.Fatalf("zero account calls: eval=%d del=%v", len(redisClient.evalCalls), redisClient.delCalls)
	}
	wantDel := "billing:credit-packs:context:v1:" + hex.EncodeToString(func() []byte {
		sum := sha256.Sum256([]byte("customer-1"))
		return sum[:]
	}())[:20]
	if !reflect.DeepEqual(redisClient.delCalls[0], []string{wantDel}) {
		t.Fatalf("del key = %v", redisClient.delCalls[0])
	}

	cacheErr := errors.New("cache unavailable")
	client = New(testPolarEnv(nil, &fakeCacheProvider{err: cacheErr}))
	if err := client.InvalidatePolarPlanCache(context.Background(), "customer-1", []string{"a"}, "v"); err != cacheErr {
		t.Fatalf("cache provider error = %v", err)
	}
	client = New(&platform.Env{})
	if err := client.InvalidatePolarPlanCache(context.Background(), "customer-1", nil, "v"); err == nil {
		t.Fatal("missing cache accepted")
	}
}

func TestApplyPolarCreditsProjectionFreePackMixedUnitsAndCacheKeys(t *testing.T) {
	redisClient := &fakeRedis{}
	cache := &fakeCacheProvider{client: redisClient}
	env := testPolarEnv(nil, cache)
	client := New(env)
	occurred := time.Date(2026, 9, 4, 10, 0, 0, 123000000, time.UTC)
	owner := testOwner("free", domain.PolarAccount{Type: "twitch", ID: "twitch-1"}, domain.PolarAccount{Type: "twitch", ID: "twitch-2"})
	store := &fakePlanStore{}
	store.saveFunc = func(ownerID string, at time.Time, key string, meters []any) (*domain.PolarOwner, bool, error) {
		updated := *owner
		updated.CreditSnapshot = &domain.PolarCreditSnapshot{OccurredAt: at, EventKey: key, Meters: append([]any(nil), meters...)}
		return &updated, true, nil
	}
	client.planStoreImpl = store
	payload := bson.M{
		"customerId":          "polar-customer",
		"activeSubscriptions": bson.A{},
		"meters": bson.A{
			bson.M{"meter_id": "other", "balance": float64(-9)},
			bson.M{"meter_id": billing.AICreditsMeterID, "credited_units": float64(40000), "consumed_units": float64(26312), "balance": float64(13688)},
		},
	}
	err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "event-é😀", Payload: payload,
	})
	if err != nil {
		t.Fatalf("credits projection: %v", err)
	}
	if len(store.saveCalls) != 1 || store.saveCalls[0].ownerID != testOwnerID ||
		store.saveCalls[0].eventKey != "event-é😀" || store.saveCalls[0].occurredAt != occurred {
		t.Fatalf("save call = %+v", store.saveCalls)
	}
	meters := store.saveCalls[0].meters
	aiMeter := docMapForTest(meters[1])
	if aiMeter["includesPlanCredits"] != false {
		t.Fatalf("mapped AI meter = %+v", aiMeter)
	}
	if docMapForTest(meters[0])["includesPlanCredits"] != nil {
		t.Fatalf("unrelated meter mutated: %+v", meters[0])
	}
	if !reflect.DeepEqual(cache.callers, []string{"PolarCreditsProjection"}) || len(redisClient.evalCalls) != 2 {
		t.Fatalf("cache callers=%v eval=%d", cache.callers, len(redisClient.evalCalls))
	}
	wantVersion := fmt.Sprintf("%013d:event-é😀", occurred.UnixMilli())
	for index, account := range []string{"twitch-1", "twitch-2"} {
		call := redisClient.evalCalls[index]
		wantKeys := []string{
			"twitch:" + account + ":ai:credits",
			"twitch:" + account + ":ai:exhaust",
			account + ":ai:exhaust",
			"twitch:" + account + ":ai:credits:polar-version",
			"twitch:" + account + ":ai:credits:plan-version",
		}
		if !reflect.DeepEqual(call.Keys, wantKeys) {
			t.Fatalf("keys = %v", call.Keys)
		}
		if call.Args[0] != wantVersion || call.Args[2] != "0" || call.Args[3] != "300" || call.Args[4] != "" {
			t.Fatalf("args = %v", call.Args)
		}
		var credits map[string]any
		if err := json.Unmarshal([]byte(call.Args[1].(string)), &credits); err != nil {
			t.Fatalf("credits JSON: %v", err)
		}
		want := map[string]any{
			"version": float64(3), "used": float64(26312), "hasCreditPack": true, "limit": float64(65000),
			"balance": float64(38688), "meterId": billing.AICreditsMeterID,
			"updatedAt": "2026-09-04T10:00:00.123Z", "available": true, "status": "available",
		}
		if !reflect.DeepEqual(credits, want) {
			t.Fatalf("credits = %#v, want %#v", credits, want)
		}
		if call.Script != syncCreditsScript {
			t.Fatalf("script mismatch")
		}
	}
}

func TestApplyPolarCreditsProjectionIncludesPlanFlagAndVersionMarker(t *testing.T) {
	redisClient := &fakeRedis{}
	env := testPolarEnv(nil, &fakeCacheProvider{client: redisClient})
	client := New(env)
	occurred := time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
	eventAt := occurred.Add(-time.Hour)
	owner := &domain.PolarOwner{
		ID: testOwnerID, PolarCustomerID: "polar-customer", PlanTier: "free",
		PlanEventAt: &eventAt, PlanEventKey: "managed-key",
		Accounts: []domain.PolarAccount{{Type: "twitch", ID: "twitch-1"}},
	}
	store := &fakePlanStore{}
	store.saveFunc = func(_ string, at time.Time, key string, meters []any) (*domain.PolarOwner, bool, error) {
		updated := *owner
		updated.CreditSnapshot = &domain.PolarCreditSnapshot{OccurredAt: at, EventKey: key, Meters: append([]any(nil), meters...)}
		return &updated, true, nil
	}
	client.planStoreImpl = store
	payload := bson.M{
		"customerId": "polar-customer",
		"meters": bson.A{
			bson.M{"meter_id": legacyUsageMeterID, "balance": float64(100)},
			bson.M{"meter_id": billing.AICreditsMeterID, "credited_units": float64(40000), "consumed_units": float64(30), "balance": float64(-30)},
		},
	}
	if err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "event-1", Payload: payload,
	}); err != nil {
		t.Fatalf("projection: %v", err)
	}
	if got := docMapForTest(store.saveCalls[0].meters[1])["includesPlanCredits"]; got != true {
		t.Fatalf("missing subscriptions should include plan credits: %#v", got)
	}
	call := redisClient.evalCalls[0]
	wantPlanVersion := fmt.Sprintf("%013d:managed-key", eventAt.UnixMilli())
	if call.Args[4] != wantPlanVersion || call.Args[2] != "0" {
		t.Fatalf("args = %v", call.Args)
	}
	var credits map[string]any
	if err := json.Unmarshal([]byte(call.Args[1].(string)), &credits); err != nil {
		t.Fatalf("credits JSON: %v", err)
	}
	// Paid plan credits are already counted in the 200000 Premium limit; the
	// snapshot's consumed units (30) are the source-of-truth usage.
	if credits["__polar_plan_version"] != wantPlanVersion || credits["limit"] != float64(40000) {
		t.Fatalf("credits = %#v", credits)
	}
}

func TestApplyPolarCreditsProjectionLegacyExhaustionAndMarkerlessGuard(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		meters      func() []any
		planTier    string
		wantEval    bool
		wantJSON    bool
		wantExhaust string
	}{
		{
			name: "legacy negative",
			meters: func() []any {
				return []any{bson.M{"meter_id": legacyUsageMeterID, "balance": float64(-2)}}
			},
			planTier: "free", wantEval: true, wantJSON: false, wantExhaust: "1",
		},
		{
			name: "legacy zero",
			meters: func() []any {
				return []any{bson.M{"meter_id": legacyUsageMeterID, "balance": float64(0)}}
			},
			planTier: "free", wantEval: true, wantJSON: false, wantExhaust: "1",
		},
		{
			name: "legacy positive with current meter winning",
			meters: func() []any {
				return []any{
					bson.M{"meter_id": legacyUsageMeterID, "balance": float64(-100)},
					bson.M{"meter_id": billing.AICreditsMeterID, "consumed_units": float64(30), "balance": float64(-30)},
				}
			},
			planTier: "free", wantEval: true, wantJSON: true, wantExhaust: "0",
		},
		{
			name: "empty meters submit version without credits or exhaustion",
			meters: func() []any {
				return []any{}
			},
			planTier: "free", wantEval: true, wantJSON: false, wantExhaust: "",
		},
		{
			name: "markerless free pack snapshot preserved",
			meters: func() []any {
				return []any{bson.M{"meter_id": billing.AICreditsMeterID, "credited_units": float64(40000), "balance": float64(13688)}}
			},
			planTier: "free", wantEval: false,
		},
	} {
		redisClient := &fakeRedis{}
		env := testPolarEnv(nil, &fakeCacheProvider{client: redisClient})
		client := New(env)
		occurred := time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
		owner := &domain.PolarOwner{
			ID: testOwnerID, PolarCustomerID: "polar-customer", PlanTier: testCase.planTier,
			Accounts: []domain.PolarAccount{{Type: "twitch", ID: "twitch-1"}},
		}
		store := &fakePlanStore{}
		store.saveFunc = func(_ string, at time.Time, key string, meters []any) (*domain.PolarOwner, bool, error) {
			updated := *owner
			updated.CreditSnapshot = &domain.PolarCreditSnapshot{OccurredAt: at, EventKey: key, Meters: testCase.meters()}
			return &updated, true, nil
		}
		client.planStoreImpl = store
		err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
			Owner: *owner, OccurredAt: occurred, EventKey: "event", Payload: bson.M{"meters": bson.A{}},
		})
		if err != nil {
			t.Fatalf("%s: %v", testCase.name, err)
		}
		if testCase.wantEval {
			if len(redisClient.evalCalls) != 1 {
				t.Fatalf("%s: eval calls = %d", testCase.name, len(redisClient.evalCalls))
			}
			call := redisClient.evalCalls[0]
			if testCase.wantJSON != (call.Args[1] != "") || call.Args[2] != testCase.wantExhaust {
				t.Fatalf("%s: args = %v", testCase.name, call.Args)
			}
		} else {
			if len(redisClient.evalCalls) != 0 || len(env.Cache.(*fakeCacheProvider).callers) != 0 {
				t.Fatalf("%s: markerless guard touched cache: eval=%d callers=%v",
					testCase.name, len(redisClient.evalCalls), env.Cache.(*fakeCacheProvider).callers)
			}
		}
	}
}

func TestApplyPolarCreditsProjectionFailurePaths(t *testing.T) {
	occurred := time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
	payload := bson.M{"meters": bson.A{bson.M{"meter_id": billing.AICreditsMeterID, "balance": float64(10)}}}
	owner := testOwner("premium", domain.PolarAccount{Type: "twitch", ID: "twitch-1"})

	client := New(nil)
	client.planStoreImpl = &fakePlanStore{
		save: &domain.PolarOwner{PlanTier: "premium"}, saveFound: true,
	}
	err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "e", Payload: payload,
	})
	if err == nil || err.Error() != "Polar owner credit snapshot could not be persisted" {
		t.Fatalf("missing snapshot error = %v", err)
	}

	client.planStoreImpl = &fakePlanStore{saveFound: false}
	err = client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "e", Payload: payload,
	})
	var prerequisite *domain.PrerequisiteMissingError
	if !errors.As(err, &prerequisite) || prerequisite.Prerequisite != "owner:Polar owner credit snapshot could not be persisted" {
		t.Fatalf("missing owner prerequisite = %v", err)
	}

	saveErr := errors.New("mongo failed")
	client.planStoreImpl = &fakePlanStore{saveErr: saveErr}
	if err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "e", Payload: payload,
	}); err != saveErr {
		t.Fatalf("save error = %v", err)
	}

	// Missing meters error happens before persistence.
	store := &fakePlanStore{}
	client.planStoreImpl = store
	if err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "e", Payload: bson.M{},
	}); err == nil || !strings.Contains(err.Error(), "missing meters") || len(store.saveCalls) != 0 {
		t.Fatalf("missing meters = %v calls=%d", err, len(store.saveCalls))
	}

	// Cache errors propagate after snapshot persistence.
	cacheErr := errors.New("cache unavailable")
	env := testPolarEnv(nil, &fakeCacheProvider{err: cacheErr})
	client = New(env)
	store = &fakePlanStore{}
	store.saveFunc = func(_ string, at time.Time, key string, meters []any) (*domain.PolarOwner, bool, error) {
		updated := *owner
		updated.CreditSnapshot = &domain.PolarCreditSnapshot{OccurredAt: at, EventKey: key, Meters: append([]any(nil), meters...)}
		return &updated, true, nil
	}
	client.planStoreImpl = store
	if err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "e", Payload: payload,
	}); err != cacheErr {
		t.Fatalf("cache error = %v", err)
	}

	// Eval failures also propagate.
	redisClient := &fakeRedis{evalErr: errors.New("eval failed")}
	client = New(testPolarEnv(nil, &fakeCacheProvider{client: redisClient}))
	client.planStoreImpl = store
	if err := client.ApplyPolarCreditsProjection(context.Background(), domain.PolarCreditsProjectionInput{
		Owner: *owner, OccurredAt: occurred, EventKey: "e", Payload: payload,
	}); err == nil || err.Error() != "eval failed" {
		t.Fatalf("eval error = %v", err)
	}
}

func TestPlanAndCreditProjectionDocumentShapes(t *testing.T) {
	ownerID := bson.NewObjectID()
	observed := time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
	until := observed.Add(24 * time.Hour)
	filter := planProjectionFilter(ownerID, "polar-customer", observed, "event-1")
	wantFilter := bson.M{
		"_id":                  ownerID,
		"polar_sh_customer_id": "polar-customer",
		"$or": bson.A{
			bson.M{"polar_plan_event_at": bson.M{"$exists": false}},
			bson.M{"polar_plan_event_at": bson.M{"$lt": observed}},
			bson.M{"polar_plan_event_at": observed, "polar_plan_event_key": bson.M{"$lte": "event-1"}},
		},
	}
	if !reflect.DeepEqual(filter, wantFilter) {
		t.Fatalf("plan filter = %#v", filter)
	}
	if filter["polar_sh_customer_id"] != "polar-customer" {
		t.Fatalf("pinned customer = %#v", filter["polar_sh_customer_id"])
	}
	noCustomer := planProjectionFilter(ownerID, "", observed, "event-1")
	if value, exists := noCustomer["polar_sh_customer_id"]; !exists || value != nil {
		t.Fatalf("empty pinned customer = %#v exists=%v", value, exists)
	}
	set := planProjectionSet(domain.PolarPlanWrite{
		PlanTier: "premium", PlanUntil: &until, ObservedAt: observed,
		EventKey: "event-1", Fingerprint: "fp", NeedsEffects: true,
	})
	if set["plan_tier"] != "premium" || set["polar_plan_event_key"] != "event-1" ||
		set["polar_plan_effects_pending"] != true || set["plan_tier_until"] != until {
		t.Fatalf("plan set = %#v", set)
	}
	noEffects := planProjectionSet(domain.PolarPlanWrite{PlanTier: "free", ObservedAt: observed, EventKey: "e"})
	if _, exists := noEffects["polar_plan_effects_pending"]; exists {
		t.Fatalf("pending set when no effects: %#v", noEffects)
	}
	if noEffects["plan_tier_until"] != nil {
		t.Fatalf("null until = %#v", noEffects["plan_tier_until"])
	}

	creditFilter := creditSnapshotFilter(ownerID, observed, "event-1")
	wantCreditFilter := bson.M{
		"_id": ownerID,
		"$or": bson.A{
			bson.M{"polar_credit_snapshot.occurredAt": bson.M{"$exists": false}},
			bson.M{"polar_credit_snapshot.occurredAt": bson.M{"$lt": observed}},
			bson.M{"polar_credit_snapshot.occurredAt": observed, "polar_credit_snapshot.eventKey": bson.M{"$lte": "event-1"}},
		},
	}
	if !reflect.DeepEqual(creditFilter, wantCreditFilter) {
		t.Fatalf("credit filter = %#v", creditFilter)
	}
	document := creditSnapshotDocument(observed, "event-1", nil)
	meters, ok := document["meters"].(bson.A)
	if !ok || meters == nil || len(meters) != 0 {
		t.Fatalf("empty meters must encode as empty array: %#v", document)
	}
}

func docMapForTest(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case bson.M:
		return map[string]any(typed)
	case bson.D:
		out := map[string]any{}
		for _, element := range typed {
			out[element.Key] = element.Value
		}
		return out
	default:
		return map[string]any{}
	}
}

func TestAdjustUsageRetentionAndClearPendingDelegation(t *testing.T) {
	client := New(nil)
	var gotChannels []string
	var gotTier string
	client.retentionImpl = func(_ context.Context, channelIDs []string, planTier string) error {
		gotChannels = append([]string(nil), channelIDs...)
		gotTier = planTier
		return nil
	}
	if err := client.AdjustUsageRetention(context.Background(), []string{"tw-1", "tw-2"}, "pro"); err != nil {
		t.Fatalf("adjust retention: %v", err)
	}
	if !reflect.DeepEqual(gotChannels, []string{"tw-1", "tw-2"}) || gotTier != "pro" {
		t.Fatalf("retention args = %v %q", gotChannels, gotTier)
	}
	failure := errors.New("retention failed")
	client.retentionImpl = func(context.Context, []string, string) error { return failure }
	if err := client.AdjustUsageRetention(context.Background(), []string{"tw-1"}, "free"); err != failure {
		t.Fatalf("retention error = %v", err)
	}

	store := &fakePlanStore{}
	client = New(nil)
	client.planStoreImpl = store
	if err := client.ClearPolarPlanEffectsPending(context.Background(), testOwnerID, "event-é😀"); err != nil {
		t.Fatalf("clear pending: %v", err)
	}
	if len(store.clearCalls) != 1 || store.clearCalls[0].ownerID != testOwnerID ||
		store.clearCalls[0].eventKey != "event-é😀" {
		t.Fatalf("clear calls = %+v", store.clearCalls)
	}
	store.clearErr = failure
	if err := client.ClearPolarPlanEffectsPending(context.Background(), testOwnerID, "e"); err != failure {
		t.Fatalf("clear error = %v", err)
	}
}
