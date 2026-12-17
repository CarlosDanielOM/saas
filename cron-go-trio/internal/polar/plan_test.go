package polar

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const ownerHex = "64b7f0c2a1b2c3d4e5f60718"

type harness struct {
	deps      *Deps
	users     *fakeUsers
	cache     *fakeCache
	retention [][]string
	tiers     []string
	stateCall int
	state     State
	stateErr  error
	now       time.Time
}

func newHarness(t *testing.T, owner *User) *harness {
	h := &harness{users: newUsers(owner), cache: newCache(), now: at("2026-06-01T00:00:00.123456Z")}
	h.state = State{ID: "cus", Grants: []GrantRef{}, Subscriptions: []Subscription{sub("s", billing.PremiumProductID, "active", "2026-07-01T00:00:00Z")}}
	h.deps = &Deps{
		Users: h.users, PlanCache: h.cache, CreditsCache: h.cache,
		CustomerState: func(_ context.Context, id string) (State, error) {
			h.stateCall++
			if id != "cus" {
				t.Errorf("state requested for %q", id)
			}
			return h.state, h.stateErr
		},
		Grace: noGrace,
		AdjustRetention: func(_ context.Context, ids []string, tier string) error {
			h.retention = append(h.retention, ids)
			h.tiers = append(h.tiers, tier)
			return nil
		},
		Now: func() time.Time { return h.now },
	}
	return h
}

func owner(t *testing.T) *User {
	return &User{ID: oid(t, ownerHex), CustomerID: "cus", PlanTier: billing.Free,
		Accounts: []Account{{Type: "twitch", ID: "111", Name: "Ñandú"}, {Type: "kick", ID: "k"}, {Type: "twitch", ID: "222", Name: "b"}}}
}

func event(key, typ string, payload bson.M) domain.Event {
	return domain.Event{ID: bson.NewObjectID(), EventKey: key, Source: Source, SourceEventID: key, Type: typ, Topic: "domain", SchemaVersion: 1,
		OwnerUserID: ownerHex, Subject: bson.M{"provider": "polar", "kind": "customer", "id": "cus"},
		OccurredAt: at("2026-05-31T00:00:00Z"), JournaledAt: at("2026-05-31T00:00:01Z"), ExpiresAt: at("2027-05-31T00:00:00Z"),
		Payload: payload, Metadata: bson.M{"originalEventType": "subscription.updated"}}
}

func TestPlanProjectsEffectsOnceAndReplaysIdempotently(t *testing.T) {
	h := newHarness(t, owner(t))
	h.cache.kv["twitch:111:ai:credits"] = "stale"
	h.cache.kv[billing.CreditPackBillingContextCacheKey("cus")] = "ctx"
	e := event("k1", "billing.subscription.updated", bson.M{"customerId": "cus", "subscriptionId": "s", "productId": billing.PremiumProductID, "status": "active", "cadence": "monthly"})
	if err := h.deps.Plan(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	u := h.users.users[oid(t, ownerHex)]
	if u.PlanTier != billing.Premium || !u.PlanUntil.Equal(at("2026-07-01T00:00:00Z")) || u.PlanEffectsPending || u.PlanEventKey != "k1" {
		t.Fatalf("user = %+v", u)
	}
	if !u.PlanEventAt.Equal(at("2026-06-01T00:00:00.123Z")) {
		t.Fatalf("observedAt must be millisecond lookup time, got %v", u.PlanEventAt)
	}
	if len(h.retention) != 1 || len(h.retention[0]) != 2 || h.retention[0][0] != "111" || h.tiers[0] != billing.Premium {
		t.Fatalf("retention = %v %v", h.retention, h.tiers)
	}
	version := "1780272000123:k1"
	if h.cache.kv[billing.PlanCacheFenceKey("111")] != version || h.cache.kv[billing.PlanCacheFenceKey("222")] != version {
		t.Fatalf("fences = %v", h.cache.kv)
	}
	if _, ok := h.cache.kv["twitch:111:ai:credits"]; ok {
		t.Fatal("credits snapshot not invalidated")
	}
	if _, ok := h.cache.kv[billing.CreditPackBillingContextCacheKey("cus")]; ok {
		t.Fatal("credit pack context not invalidated")
	}
	evals := h.cache.evals
	if err := h.deps.Plan(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(h.retention) != 1 || h.cache.evals != evals {
		t.Fatal("replay repeated effects")
	}
}

func TestPlanKeepsPendingUntilEffectsSucceed(t *testing.T) {
	h := newHarness(t, owner(t))
	h.cache.err = errors.New("valkey down")
	e := event("k1", "billing.subscription.updated", bson.M{"customerId": "cus"})
	if err := h.deps.Plan(context.Background(), e); err == nil {
		t.Fatal("cache failure swallowed")
	}
	if u := h.users.users[oid(t, ownerHex)]; !u.PlanEffectsPending || u.PlanTier != billing.Premium {
		t.Fatalf("pending bit lost: %+v", u)
	}
	h.cache.err = nil
	h.now = h.now.Add(time.Second)
	if err := h.deps.Plan(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if u := h.users.users[oid(t, ownerHex)]; u.PlanEffectsPending || len(h.retention) != 2 {
		t.Fatalf("retry did not finish effects: %+v", u)
	}
}

func TestPlanOrderingRaceAndFence(t *testing.T) {
	o := owner(t)
	later := at("2026-06-02T00:00:00Z")
	o.PlanEventAt, o.PlanEventKey, o.PlanTier = &later, "z", billing.Premium
	o.PlanUntil = ptr(at("2026-07-01T00:00:00Z"))
	h := newHarness(t, o)
	e := event("k1", "billing.subscription.updated", bson.M{"customerId": "cus"})
	if err := h.deps.Plan(context.Background(), e); err != nil {
		t.Fatalf("equal outcome must be accepted, got %v", err)
	}
	if h.users.writes != 0 || len(h.retention) != 0 {
		t.Fatal("older lookup overwrote a newer projection")
	}
	h.state.Subscriptions = nil
	h.state.Subscriptions = []Subscription{}
	if err := h.deps.Plan(context.Background(), e); err == nil {
		t.Fatal("divergent lost race must retry")
	}
	// A newer persistent fence blocks an older invalidation.
	h2 := newHarness(t, owner(t))
	h2.cache.kv[billing.PlanCacheFenceKey("111")] = "9999999999999:z"
	h2.cache.kv["twitch:111:ai:credits"] = "newer"
	if err := h2.deps.Plan(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if h2.cache.kv["twitch:111:ai:credits"] != "newer" || h2.cache.kv[billing.PlanCacheFenceKey("222")] == "" {
		t.Fatal("fence not honored per channel")
	}
}

func TestPlanGuards(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, owner(t))
	// Gift and credit pack orders are not plan signals.
	if err := h.deps.Plan(ctx, event("k", "billing.order.paid", bson.M{"customerId": "cus", "productId": "6e0c530d-affc-44be-a51b-e11453ef1fa7"})); err != nil || h.stateCall != 0 {
		t.Fatal("one-time order reached plan lookup")
	}
	// The payload fingerprint short-circuits an unchanged state snapshot.
	payload := bson.M{"customerId": "cus", "meters": bson.A{}, "activeSubscriptions": bson.A{}, "grantedBenefits": bson.A{}}
	fp, _ := Fingerprint(nil, nil)
	h.users.users[oid(t, ownerHex)].Fingerprint = &fp
	if err := h.deps.Plan(ctx, event("k", stateChanged, payload)); err != nil || h.stateCall != 0 {
		t.Fatalf("fingerprint shortcut missed: %v", err)
	}
	// A meter-only snapshot never revokes a legacy/manual paid tier.
	legacy := owner(t)
	legacy.PlanTier = billing.Pro
	h = newHarness(t, legacy)
	h.state.Subscriptions = []Subscription{}
	if err := h.deps.Plan(ctx, event("k", stateChanged, bson.M{"customerId": "cus", "meters": bson.A{}})); err != nil || h.users.writes != 0 {
		t.Fatal("legacy paid tier revoked by a meter snapshot")
	}
	// Customer pinned to another owner.
	pinned := owner(t)
	pinned.CustomerID = "other"
	h = newHarness(t, pinned)
	if err := h.deps.Plan(ctx, event("k", "billing.subscription.updated", bson.M{"customerId": "cus"})); err == nil || err.Error() != "Polar plan customer does not match its pinned owner" {
		t.Fatalf("mismatch err = %v", err)
	}
	// Provider failure writes nothing.
	h = newHarness(t, owner(t))
	h.stateErr = errors.New("Polar HTTP 502")
	if err := h.deps.Plan(ctx, event("k", "billing.subscription.updated", bson.M{"customerId": "cus"})); err == nil || h.users.writes != 0 {
		t.Fatal("provider failure not surfaced")
	}
	// Unresolved owners are delayed prerequisites.
	e := event("k", "billing.subscription.updated", bson.M{"customerId": "nobody"})
	e.OwnerUserID, e.Subject["id"] = "", "nobody"
	if err := h.deps.Plan(ctx, e); err == nil || err.Error() != domain.Missing("owner:polar customer mapping unresolved").Error() {
		t.Fatalf("missing owner err = %v", err)
	}
}

func TestResolveOwnerRules(t *testing.T) {
	ctx := context.Background()
	linked := &User{ID: bson.NewObjectID(), CustomerID: "cus"}
	unlinked := &User{ID: oid(t, ownerHex), Accounts: []Account{{Type: "twitch", ID: "9"}}}
	users := newUsers(linked, unlinked)
	subject := bson.M{"provider": "polar", "kind": "customer", "id": "cus"}
	if id, _ := ResolveOwner(ctx, users, subject, ownerHex, ""); id != linked.ID.Hex() {
		t.Fatal("existing link must win over external ID")
	}
	subject["id"] = "new"
	if id, _ := ResolveOwner(ctx, users, subject, ownerHex, ""); id != ownerHex {
		t.Fatal("unlinked external owner not resolved")
	}
	if id, _ := ResolveOwner(ctx, users, subject, linked.ID.Hex(), ""); id != "" {
		t.Fatal("external owner linked elsewhere must not resolve")
	}
	if id, _ := ResolveOwner(ctx, users, subject, "", "9"); id != ownerHex {
		t.Fatal("legacy twitch channel not resolved")
	}
	if id, _ := ResolveOwner(ctx, users, bson.M{"provider": "polar", "kind": "resource", "id": "x"}, ownerHex, ""); id != "" {
		t.Fatal("resource subjects never resolve")
	}
}
