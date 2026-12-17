package polar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func sub(id, product, status, periodEnd string) Subscription {
	s := Subscription{ID: id, ProductID: product, Status: status, CustomerID: "cus"}
	if periodEnd != "" {
		s.CurrentPeriodEnd = instantOf(periodEnd)
	}
	return s
}

func noGrace(context.Context, string, []GrantRef) ([]Subscription, error) {
	return nil, errors.New("grace lookup must not run")
}

func TestResolvePlanUsesStateMembership(t *testing.T) {
	now := at("2026-06-01T00:00:00Z")
	state := State{ID: "cus", Grants: []GrantRef{}, Subscriptions: []Subscription{
		sub("a", billing.PremiumProductID, "active", "2026-07-01T00:00:00Z"),
		sub("b", billing.PremiumProductID, "active", "2026-08-01T00:00:00Z"),
		sub("c", billing.ProProductID, "active", "2026-05-01T00:00:00Z"), // already ended
		sub("d", billing.ProProductID, "canceled", "2026-09-01T00:00:00Z"),
		sub("e", billing.FreeProductID, "active", ""),
	}}
	plan, err := ResolvePlan(context.Background(), state, "cus", now, noGrace)
	if err != nil || plan.Tier != billing.Premium || plan.Until == nil || !plan.Until.Equal(at("2026-08-01T00:00:00Z")) {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	trial := sub("t", billing.ProProductID, "trialing", "2026-09-01T00:00:00Z")
	trial.TrialEnd = instantOf("2026-06-15T00:00:00Z")
	state.Subscriptions = append(state.Subscriptions, trial)
	plan, err = ResolvePlan(context.Background(), state, "cus", now, noGrace)
	if err != nil || plan.Tier != billing.Pro || !plan.Until.Equal(at("2026-06-15T00:00:00Z")) {
		t.Fatalf("trial plan = %+v, %v", plan, err)
	}
}

func TestResolvePlanGraceAndFailures(t *testing.T) {
	now := at("2026-06-01T00:00:00Z")
	state := State{ID: "cus", Subscriptions: []Subscription{}, Grants: []GrantRef{{ID: "g", BenefitID: "b"}}}
	grace := func(_ context.Context, customer string, grants []GrantRef) ([]Subscription, error) {
		return []Subscription{sub("p", billing.ProProductID, "past_due", "2026-05-01T00:00:00Z")}, nil
	}
	plan, err := ResolvePlan(context.Background(), state, "cus", now, grace)
	if err != nil || plan.Tier != billing.Pro || plan.Until != nil {
		t.Fatalf("grace = %+v, %v", plan, err)
	}
	foreign := func(context.Context, string, []GrantRef) ([]Subscription, error) {
		s := sub("p", billing.ProProductID, "past_due", "")
		s.CustomerID = "other"
		return []Subscription{s}, nil
	}
	if _, err := ResolvePlan(context.Background(), state, "cus", now, foreign); err == nil || !strings.Contains(err.Error(), "customer mismatch") {
		t.Fatalf("foreign grace err = %v", err)
	}
	if _, err := ResolvePlan(context.Background(), State{ID: "x", Subscriptions: []Subscription{}, Grants: []GrantRef{}}, "cus", now, noGrace); err == nil {
		t.Fatal("state of another customer accepted")
	}
	if _, err := ResolvePlan(context.Background(), State{ID: "cus"}, "cus", now, noGrace); err == nil {
		t.Fatal("missing arrays accepted")
	}
	bad := State{ID: "cus", Grants: []GrantRef{}, Subscriptions: []Subscription{{ID: "a", ProductID: billing.ProProductID, Status: "active", EndsAt: Instant{Present: true}}}}
	if _, err := ResolvePlan(context.Background(), bad, "cus", now, noGrace); err == nil || err.Error() != "Polar entitlement has an invalid expiry" {
		t.Fatalf("invalid expiry err = %v", err)
	}
	failing := func(context.Context, string, []GrantRef) ([]Subscription, error) {
		return nil, errors.New("Polar HTTP 503")
	}
	if _, err := ResolvePlan(context.Background(), state, "cus", now, failing); err == nil {
		t.Fatal("provider failure swallowed")
	}
}

func TestFingerprintMatchesSourceSerialization(t *testing.T) {
	s1 := Subscription{ID: "Ab", ProductID: "p", Status: "active", CurrentPeriodEnd: instantOf("2026-01-01T00:00:00.000999Z")}
	s2 := Subscription{ID: "aa", ProductID: "p", Status: "active"}
	got, err := Fingerprint([]Subscription{s1, s2}, []GrantRef{{"g2", "b"}, {"g1", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	// localeCompare orders "aa" before "Ab" (byte order would not).
	text := `[[["aa","p","active",null,null,null,null],["Ab","p","active","2026-01-01T00:00:00.000Z",null,null,null]],[["g1","b"],["g2","b"]]]`
	sum := sha256.Sum256([]byte(text))
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("fingerprint %s does not hash %s", got, text)
	}
	// The normalized webhook payload fingerprints identically.
	payload := bson.M{
		"activeSubscriptions": bson.A{bson.M{"id": "aa", "productId": "p", "status": "active", "currentPeriodEnd": nil},
			bson.M{"id": "Ab", "productId": "p", "status": "active", "currentPeriodEnd": "2026-01-01T00:00:00.000Z"}},
		"grantedBenefits": bson.A{bson.M{"id": "g1", "benefitId": "b"}, bson.M{"id": "g2", "benefitId": "b"}},
	}
	subs, grants, ok := PayloadEntitlements(payload)
	if !ok {
		t.Fatal("payload arrays not read")
	}
	if fp, _ := Fingerprint(subs, grants); fp != got {
		t.Fatal("payload and state fingerprints differ")
	}
	if _, err := Fingerprint([]Subscription{{ID: "x", EndsAt: Instant{Present: true}}}, nil); err == nil {
		t.Fatal("invalid date must throw like toISOString")
	}
}

func TestGraceSubscriptionsIsBounded(t *testing.T) {
	g := &fakeGetter{pages: map[string]string{
		"/v1/benefit-grants/?customer_id=cus&is_granted=true&page=1&limit=100": `{"items":[
			{"id":"g1","benefit_id":"b1","customer_id":"cus","is_granted":true,"is_revoked":false,"subscription_id":"s1"},
			{"id":"g2","benefit_id":"other","customer_id":"cus","is_granted":true,"is_revoked":false,"subscription_id":"s2"},
			{"id":"g3","benefit_id":"b3","customer_id":"cus","is_granted":true,"is_revoked":true,"subscription_id":"s3"}],"pagination":{"max_page":2}}`,
		"/v1/benefit-grants/?customer_id=cus&is_granted=true&page=2&limit=100": `{"items":[
			{"id":"g4","benefit_id":"b4","customer_id":"cus","is_granted":true,"is_revoked":false,"subscription_id":"s1"}],"pagination":{"max_page":2}}`,
		"/v1/subscriptions/s1": `{"id":"s1","product_id":"` + billing.PremiumProductID + `","status":"past_due","customer_id":"cus","current_period_end":"2026-05-01T00:00:00Z","ends_at":null}`,
	}}
	grants := []GrantRef{{"g1", "b1"}, {"g2", "b2"}, {"g3", "b3"}, {"g4", "b4"}}
	subs, err := GraceSubscriptions(context.Background(), g, "cus", grants)
	if err != nil || len(subs) != 1 || subs[0].ID != "s1" || subs[0].Status != "past_due" || subs[0].EndsAt.Present {
		t.Fatalf("subs = %+v, %v", subs, err)
	}
	many := &fakeGetter{pages: map[string]string{}}
	var items []string
	var refs []GrantRef
	for i := 0; i < 21; i++ {
		items = append(items, fmt.Sprintf(`{"id":"g%d","benefit_id":"b","customer_id":"cus","is_granted":true,"is_revoked":false,"subscription_id":"s%d"}`, i, i))
		refs = append(refs, GrantRef{fmt.Sprintf("g%d", i), "b"})
	}
	many.pages["/v1/benefit-grants/?customer_id=cus&is_granted=true&page=1&limit=100"] = `{"items":[` + strings.Join(items, ",") + `],"pagination":{"max_page":1}}`
	if _, err := GraceSubscriptions(context.Background(), many, "cus", refs); err == nil || !strings.Contains(err.Error(), "bounded scope") {
		t.Fatalf("unbounded lookup err = %v", err)
	}
}

func TestCustomerStateDecodesRest(t *testing.T) {
	g := &fakeGetter{pages: map[string]string{"/v1/customers/cus/state": `{"id":"cus","active_subscriptions":[{"id":"s","product_id":"p","status":"active","current_period_end":"2026-01-01T00:00:00.5Z","ends_at":null,"trial_start":null,"trial_end":null}],"granted_benefits":[{"id":"g","benefit_id":"b"}]}`}}
	s, err := CustomerState(context.Background(), g, "cus")
	if err != nil || s.ID != "cus" || len(s.Subscriptions) != 1 || len(s.Grants) != 1 || ISO(s.Subscriptions[0].CurrentPeriodEnd.At) != "2026-01-01T00:00:00.500Z" {
		t.Fatalf("state = %+v, %v", s, err)
	}
	g.pages["/v1/customers/cus/state"] = `{"id":"cus"}`
	s, _ = CustomerState(context.Background(), g, "cus")
	if s.Subscriptions != nil || s.Grants != nil {
		t.Fatal("absent arrays must stay nil")
	}
}
