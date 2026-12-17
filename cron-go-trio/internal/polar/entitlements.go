package polar

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// PlanEventTypes keeps the shipped provider.polar.* shapes so retained
// lifecycle rows remain replayable.
var PlanEventTypes = []string{
	"billing.order.paid", "billing.subscription.updated", "billing.customer.state.changed",
	"provider.polar.subscription.created", "provider.polar.subscription.active", "provider.polar.subscription.canceled",
	"provider.polar.subscription.uncanceled", "provider.polar.subscription.past_due", "provider.polar.subscription.revoked",
	"provider.polar.benefit_grant.created", "provider.polar.benefit_grant.updated", "provider.polar.benefit_grant.cycled",
	"provider.polar.benefit_grant.revoked",
}

// entitlementTimeout bounds each provider call; the durable delivery owns retries.
const entitlementTimeout = 10 * time.Second

// Instant is an optional provider date. Present false is null/undefined;
// Valid false is an Invalid Date.
type Instant struct {
	Present, Valid bool
	At             time.Time
}

func instantOf(v any) Instant {
	switch x := v.(type) {
	case nil:
		return Instant{}
	case string:
		t, ok := ParseDate(x)
		return Instant{Present: true, Valid: ok, At: t}
	case time.Time:
		return Instant{Present: true, Valid: true, At: Millis(x)}
	case bson.DateTime:
		return Instant{Present: true, Valid: true, At: x.Time().UTC()}
	}
	return Instant{Present: true}
}

type Subscription struct {
	ID, ProductID, Status                          string
	CurrentPeriodEnd, EndsAt, TrialStart, TrialEnd Instant
	CustomerID                                     string // grace lookups only
}

type GrantRef struct{ ID, BenefitID string }

// State is a customer's authoritative entitlement state. Nil slices mean the
// provider omitted them.
type State struct {
	ID            string
	Subscriptions []Subscription
	Grants        []GrantRef
}

type Entitlement struct {
	Tier  string
	Until *time.Time
}

type GraceLookup func(ctx context.Context, customerID string, grants []GrantRef) ([]Subscription, error)

var errInvalidTime = errors.New("Invalid time value")

func isoOrNull(i Instant) (any, error) {
	if !i.Present {
		return nil, nil
	}
	if !i.Valid {
		return nil, errInvalidTime
	}
	return ISO(i.At), nil
}

// Fingerprint ports polarEntitlementFingerprint: SHA-256 over JSON.stringify of
// subscriptions and grants, each sorted by localeCompare of its JSON text.
func Fingerprint(subs []Subscription, grants []GrantRef) (string, error) {
	rows := make([][]byte, 0, len(subs))
	for _, s := range subs {
		row := []any{s.ID, s.ProductID, s.Status}
		for _, i := range []Instant{s.CurrentPeriodEnd, s.EndsAt, s.TrialStart, s.TrialEnd} {
			v, err := isoOrNull(i)
			if err != nil {
				return "", err
			}
			row = append(row, v)
		}
		b, err := Stringify(row)
		if err != nil {
			return "", err
		}
		rows = append(rows, b)
	}
	grantRows := make([][]byte, 0, len(grants))
	for _, g := range grants {
		b, _ := Stringify([]string{g.ID, g.BenefitID})
		grantRows = append(grantRows, b)
	}
	sortLocale(rows)
	sortLocale(grantRows)
	var out bytes.Buffer
	out.WriteString("[[")
	out.Write(bytes.Join(rows, []byte(",")))
	out.WriteString("],[")
	out.Write(bytes.Join(grantRows, []byte(",")))
	out.WriteString("]]")
	sum := sha256.Sum256(out.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

// sortLocale is Array.prototype.sort (stable) with String.prototype.localeCompare
// under the root collation ICU uses for the default en locale.
func sortLocale(rows [][]byte) {
	c := collate.New(language.Und)
	sort.SliceStable(rows, func(i, j int) bool { return c.Compare(rows[i], rows[j]) < 0 })
}

// PayloadEntitlements reads the normalized webhook arrays; ok is false unless
// both are arrays.
func PayloadEntitlements(p bson.M) ([]Subscription, []GrantRef, bool) {
	subs, ok1 := p["activeSubscriptions"].(bson.A)
	grants, ok2 := p["grantedBenefits"].(bson.A)
	if !ok1 || !ok2 {
		return nil, nil, false
	}
	out := make([]Subscription, 0, len(subs))
	for _, v := range subs {
		m := toMap(v)
		out = append(out, Subscription{ID: str(m["id"]), ProductID: str(m["productId"]), Status: str(m["status"]),
			CurrentPeriodEnd: instantOf(m["currentPeriodEnd"]), EndsAt: instantOf(m["endsAt"]),
			TrialStart: instantOf(m["trialStart"]), TrialEnd: instantOf(m["trialEnd"])})
	}
	refs := make([]GrantRef, 0, len(grants))
	for _, v := range grants {
		m := toMap(v)
		refs = append(refs, GrantRef{ID: str(m["id"]), BenefitID: str(m["benefitId"])})
	}
	return out, refs, true
}

var rank = map[string]int{billing.Free: 0, billing.Premium: 1, billing.Pro: 2}

func expiry(s Subscription) (*time.Time, error) {
	dates := []Instant{s.CurrentPeriodEnd, s.EndsAt}
	if s.Status == "trialing" {
		dates = append(dates, s.TrialEnd)
	}
	var out *time.Time
	for _, d := range dates {
		if !d.Present {
			continue
		}
		if !d.Valid {
			return nil, errors.New("Polar entitlement has an invalid expiry")
		}
		if out == nil || d.At.Before(*out) {
			at := d.At
			out = &at
		}
	}
	return out, nil
}

// ResolvePlan ports resolvePolarEntitledPlan: state membership, never the
// triggering webhook's product or status, grants access.
func ResolvePlan(ctx context.Context, state State, customerID string, now time.Time, grace GraceLookup) (Entitlement, error) {
	if state.ID != customerID || state.Subscriptions == nil || state.Grants == nil {
		return Entitlement{}, errors.New("Polar entitlement state is missing or belongs to another customer")
	}
	plan := Entitlement{Tier: billing.Free}
	include := func(s Subscription, isGrace bool) error {
		if s.ID == "" || s.ProductID == "" || s.Status == "" {
			return errors.New("Malformed Polar entitlement subscription")
		}
		tier := billing.PlanTier(s.ProductID)
		if tier == billing.Free {
			return nil
		}
		var until *time.Time
		if !isGrace {
			var err error
			if until, err = expiry(s); err != nil {
				return err
			}
		}
		if until != nil && !until.After(now) {
			return nil
		}
		if rank[tier] > rank[plan.Tier] {
			plan = Entitlement{Tier: tier, Until: until}
		} else if tier == plan.Tier && (until == nil || plan.Until != nil && until.After(*plan.Until)) {
			plan.Until = until
		}
		return nil
	}
	for _, s := range state.Subscriptions {
		if s.Status == "active" || s.Status == "trialing" {
			if err := include(s, false); err != nil {
				return Entitlement{}, err
			}
		}
	}
	if len(state.Grants) > 0 && plan.Tier != billing.Pro {
		for _, g := range state.Grants {
			if g.ID == "" || g.BenefitID == "" {
				return Entitlement{}, errors.New("Malformed Polar entitlement grant")
			}
		}
		subs, err := grace(ctx, customerID, state.Grants)
		if err != nil {
			return Entitlement{}, err
		}
		for _, s := range subs {
			if s.CustomerID != customerID {
				return Entitlement{}, errors.New("Polar grace subscription customer mismatch")
			}
			if s.Status == "past_due" {
				if err := include(s, true); err != nil {
					return Entitlement{}, err
				}
			}
		}
	}
	return plan, nil
}

// --- Polar REST adapters ---------------------------------------------------

type restSubscription struct {
	ID               string `json:"id"`
	ProductID        string `json:"product_id"`
	Status           string `json:"status"`
	CustomerID       string `json:"customer_id"`
	CurrentPeriodEnd Value  `json:"current_period_end"`
	EndsAt           Value  `json:"ends_at"`
	TrialStart       Value  `json:"trial_start"`
	TrialEnd         Value  `json:"trial_end"`
}

func (r restSubscription) model() Subscription {
	return Subscription{ID: r.ID, ProductID: r.ProductID, Status: r.Status, CustomerID: r.CustomerID,
		CurrentPeriodEnd: instantOf(r.CurrentPeriodEnd.V), EndsAt: instantOf(r.EndsAt.V),
		TrialStart: instantOf(r.TrialStart.V), TrialEnd: instantOf(r.TrialEnd.V)}
}

// Getter is the shared billing Polar GET.
type Getter interface {
	Get(ctx context.Context, path string, out any) error
}

// CustomerState reads GET /v1/customers/{id}/state with a bounded deadline.
func CustomerState(ctx context.Context, polar Getter, customerID string) (State, error) {
	var raw struct {
		ID            string              `json:"id"`
		Subscriptions *[]restSubscription `json:"active_subscriptions"`
		Grants        *[]struct {
			ID        string `json:"id"`
			BenefitID string `json:"benefit_id"`
		} `json:"granted_benefits"`
	}
	ctx, cancel := context.WithTimeout(ctx, entitlementTimeout)
	defer cancel()
	if err := polar.Get(ctx, "/v1/customers/"+EncodeURIComponent(customerID)+"/state", &raw); err != nil {
		return State{}, err
	}
	state := State{ID: raw.ID}
	if raw.Subscriptions != nil {
		state.Subscriptions = make([]Subscription, 0, len(*raw.Subscriptions))
		for _, s := range *raw.Subscriptions {
			state.Subscriptions = append(state.Subscriptions, s.model())
		}
	}
	if raw.Grants != nil {
		state.Grants = make([]GrantRef, 0, len(*raw.Grants))
		for _, g := range *raw.Grants {
			state.Grants = append(state.Grants, GrantRef{ID: g.ID, BenefitID: g.BenefitID})
		}
	}
	return state, nil
}

// GraceSubscriptions ports loadPolarGraceSubscriptions: resolve grants to their
// actual subscriptions, at most 5 pages and 20 subscriptions, 4 at a time.
func GraceSubscriptions(ctx context.Context, polar Getter, customerID string, grants []GrantRef) ([]Subscription, error) {
	requested := make(map[string]string, len(grants))
	for _, g := range grants {
		requested[g.ID] = g.BenefitID
	}
	var ids []string
	for page := 1; page <= 5; page++ {
		var res struct {
			Items []struct {
				ID             string  `json:"id"`
				BenefitID      string  `json:"benefit_id"`
				CustomerID     string  `json:"customer_id"`
				IsGranted      bool    `json:"is_granted"`
				IsRevoked      bool    `json:"is_revoked"`
				SubscriptionID *string `json:"subscription_id"`
			} `json:"items"`
			Pagination struct {
				MaxPage int `json:"max_page"`
			} `json:"pagination"`
		}
		path := "/v1/benefit-grants/?" + SearchParams("customer_id", customerID, "is_granted", "true", "page", strconv.Itoa(page), "limit", "100")
		pageCtx, cancel := context.WithTimeout(ctx, entitlementTimeout)
		err := polar.Get(pageCtx, path, &res)
		cancel()
		if err != nil {
			return nil, err
		}
		for _, g := range res.Items {
			want, ok := requested[g.ID]
			if !ok || want != g.BenefitID || g.CustomerID != customerID || !g.IsGranted || g.IsRevoked || g.SubscriptionID == nil || *g.SubscriptionID == "" {
				continue
			}
			if !slices.Contains(ids, *g.SubscriptionID) {
				ids = append(ids, *g.SubscriptionID)
			}
		}
		if len(ids) > 20 {
			return nil, errors.New("Polar entitlement subscription lookup exceeded bounded scope")
		}
		if page >= res.Pagination.MaxPage {
			return fetchSubscriptions(ctx, polar, ids)
		}
	}
	return nil, errors.New("Polar entitlement grant lookup exceeded bounded scope")
}

func fetchSubscriptions(ctx context.Context, polar Getter, ids []string) ([]Subscription, error) {
	out := make([]Subscription, 0, len(ids))
	for offset := 0; offset < len(ids); offset += 4 {
		batch := ids[offset:min(offset+4, len(ids))]
		results := make([]Subscription, len(batch))
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		for i, id := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var s restSubscription
				callCtx, cancel := context.WithTimeout(ctx, entitlementTimeout)
				defer cancel()
				errs[i] = polar.Get(callCtx, "/v1/subscriptions/"+EncodeURIComponent(id), &s)
				results[i] = s.model()
			}()
		}
		wg.Wait()
		for _, e := range errs {
			if e != nil {
				return nil, e
			}
		}
		out = append(out, results...)
	}
	return out, nil
}

// --- small BSON helpers ----------------------------------------------------

func str(v any) string { s, _ := v.(string); return s }

// toMap converts BSON documents (bson.M or bson.D) to string-keyed maps.
func toMap(v any) map[string]any {
	switch x := v.(type) {
	case bson.M:
		return map[string]any(x)
	case map[string]any:
		return x
	case bson.D:
		m := make(map[string]any, len(x))
		for _, e := range x {
			m[e.Key] = e.Value
		}
		return m
	}
	return nil
}

// bsonNumber reads native BSON numerics.
func bsonNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// JSNumber is the BSON type the Node driver writes for a JavaScript number:
// int32 for integers in range, otherwise double.
func JSNumber(f float64) any {
	if f >= math.MinInt32 && f <= math.MaxInt32 && f == math.Trunc(f) && !(f == 0 && math.Signbit(f)) {
		return int32(f)
	}
	return f
}
