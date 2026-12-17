package usage

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
)

// Product IDs the credit source classification recognises
// (credit_packs.ts and credit_gift_provider.ts at bb6f4075).
var (
	CreditPackProductIDs = []string{
		"45c32959-3fa2-41a6-855c-bbeafcf9ce3c", "2f446a84-69a9-42f6-96ed-6be2b31fdf0c", "4315e89b-bf47-4ddd-a889-e6be6056853d",
		"44d391d1-8952-408d-ad51-06200404d3ad", "44a6baba-e057-4af7-82c4-ec8ddd528913", "ac85860a-dee1-4399-9c32-932229d112c1",
	}
	GiftFulfillmentProductIDs = []string{
		"f14a61f4-a572-4c05-bf4e-1b013d0dc77a", "019b6291-80a0-4b31-bb09-feaaa9afe5eb", "3f6010b6-4108-4bf9-ab83-b035eeed6962",
	}
)

// CreditSourceReads are the reporting-only Polar lookups. Grant reports
// found=false for an unknown grant. Values are raw decoded JSON.
type CreditSourceReads interface {
	Grant(ctx context.Context, id string) (any, bool, error)
	Order(ctx context.Context, id string) (any, error)
}

// CreditSourceReadsFactory builds reads for one customer and one sync.
type CreditSourceReadsFactory func(customerID string) CreditSourceReads

// CreditSource is one verified purpose of a meter credit event.
type CreditSource struct{ EventID, Type string }

// jv is a JavaScript value: ok=false is undefined.
type jv struct {
	v  any
	ok bool
}

func defined(v any) jv { return jv{v, true} }

// get is property access; reading from null or undefined is a TypeError.
func (j jv) get(key string) (jv, error) {
	if !j.ok || j.v == nil {
		return jv{}, errTypeError
	}
	m, isObject := j.v.(map[string]any)
	if !isObject {
		return jv{}, nil
	}
	v, ok := m[key]
	return jv{v, ok}, nil
}

// opt is optional chaining (?.).
func (j jv) opt(key string) jv {
	if !j.ok || j.v == nil {
		return jv{}
	}
	out, _ := j.get(key)
	return out
}

func (j jv) truthy() bool { return jsTruthy(j.v, j.ok) }

// strictEqual is === for decoded JSON values; objects are equal only to
// themselves, which never happens between two separate reads.
func strictEqual(a, b jv) bool {
	if !a.ok || !b.ok {
		return a.ok == b.ok
	}
	switch x := a.v.(type) {
	case nil:
		return b.v == nil
	case string:
		y, ok := b.v.(string)
		return ok && x == y
	case bool:
		y, ok := b.v.(bool)
		return ok && x == y
	case float64:
		y, ok := b.v.(float64)
		return ok && x == y
	}
	return false
}

func eitherKey(m jv, camel, snake string) jv {
	if v := m.opt(camel); v.ok && v.v != nil {
		return v
	}
	return m.opt(snake)
}

func eventMillis(event map[string]any) (float64, bool) {
	at, ok := eventTime(event)
	if !ok {
		return math.NaN(), false
	}
	return float64(at.UnixMilli()), true
}

func textID(v jv) (string, bool) {
	s, ok := v.v.(string)
	return s, v.ok && ok && idToken(s)
}

type creditMatch struct {
	credit, benefit int
	grant           jv
}

// ClassifyCreditSources is classifyPolarCreditSources. Polar's credit
// events carry no grant or order ID; only a unique meter credit and benefit
// pair within 5 s, verified against the customer's grant, meter and order,
// is classified. Purpose is never inferred from rollover, plan or amount.
func ClassifyCreditSources(ctx context.Context, customerID string, events []map[string]any, reads CreditSourceReads) ([]CreditSource, error) {
	type timed struct {
		event map[string]any
		at    float64
	}
	var credits, benefits []timed
	for _, event := range events {
		m := defined(metadataOf(event))
		at, okAt := eventMillis(event)
		_, okID := textID(defined(event["id"]))
		_, hasID := event["id"]
		units, unitsOK := m.opt("units").v.(float64)
		_, rolloverOK := m.opt("rollover").v.(bool)
		meter := eitherKey(m, "meterId", "meter_id")
		if event["name"] == "meter.credited" && hasID && okID && meter.ok && meter.v == billing.MeterID &&
			unitsOK && doc.IsFinite(units) && units > 0 && rolloverOK && okAt {
			credits = append(credits, timed{event, at})
		}
		name := event["name"]
		benefitType := eitherKey(m, "benefitType", "benefit_type")
		_, grantOK := textID(eitherKey(m, "benefitGrantId", "benefit_grant_id"))
		if (name == "benefit.granted" || name == "benefit.cycled") && benefitType.ok && benefitType.v == "meter_credit" && grantOK && okAt {
			benefits = append(benefits, timed{event, at})
		}
	}
	grants := map[string]jv{}
	var matches []creditMatch
	for bi, benefit := range benefits {
		var nearby []int
		for ci, credit := range credits {
			if benefit.at >= credit.at && benefit.at-credit.at <= CreditSourceMatchMS {
				nearby = append(nearby, ci)
			}
		}
		if len(nearby) == 0 {
			continue
		}
		m := defined(metadataOf(benefit.event))
		id, _ := textID(eitherKey(m, "benefitGrantId", "benefit_grant_id"))
		grant, cached := grants[id]
		if !cached {
			found, ok, err := reads.Grant(ctx, id)
			if err != nil {
				return nil, err
			}
			if !ok || found == nil {
				continue
			}
			grant = defined(found)
			grants[id] = grant
		}
		valid, err := grantMatches(grant, id, customerID, eitherKey(m, "benefitId", "benefit_id"))
		if err != nil {
			return nil, err
		}
		if !valid {
			continue
		}
		benefitObject, _ := grant.get("benefit")
		properties, err := benefitObject.get("properties")
		if err != nil {
			return nil, err
		}
		subscription, _ := grant.get("subscription_id")
		for _, ci := range nearby {
			cm := defined(metadataOf(credits[ci].event))
			// Subscription amounts can change after a historical cycle. One-time
			// purchases and gifts must match their grant's exact credited quantity.
			grantRollover, _ := properties.get("rollover")
			grantUnits, _ := properties.get("units")
			if !strictEqual(cm.opt("rollover"), grantRollover) || (!subscription.truthy() && !strictEqual(cm.opt("units"), grantUnits)) {
				continue
			}
			matches = append(matches, creditMatch{ci, bi, grant})
		}
	}
	var result []CreditSource
	orders := map[string]jv{}
	for _, match := range matches {
		sameCredit, sameBenefit := 0, 0
		for _, other := range matches {
			if other.credit == match.credit {
				sameCredit++
			}
			if other.benefit == match.benefit {
				sameBenefit++
			}
		}
		if sameCredit != 1 || sameBenefit != 1 {
			continue
		}
		eventID := jsToString(credits[match.credit].event["id"])
		subscription, _ := match.grant.get("subscription_id")
		orderID, _ := match.grant.get("order_id")
		switch {
		case subscription.truthy() && !orderID.truthy():
			result = append(result, CreditSource{eventID, "subscription_credits"})
		case orderID.truthy() && !subscription.truthy():
			key := fmt.Sprintf("%T:%v", orderID.v, orderID.v)
			order, cached := orders[key]
			if !cached {
				found, err := reads.Order(ctx, jsToString(orderID.v))
				if err != nil {
					return nil, err
				}
				order = defined(found)
				orders[key] = order
			}
			kind, err := orderSource(order, orderID, customerID)
			if err != nil {
				return nil, err
			}
			if kind != "" {
				result = append(result, CreditSource{eventID, kind})
			}
		}
	}
	return result, nil
}

func grantMatches(grant jv, id, customerID string, benefitID jv) (bool, error) {
	gid, err := grant.get("id")
	if err != nil {
		return false, err
	}
	gcustomer, _ := grant.get("customer_id")
	gbenefitID, _ := grant.get("benefit_id")
	if !strictEqual(gid, defined(id)) || !strictEqual(gcustomer, defined(customerID)) || !strictEqual(gbenefitID, benefitID) {
		return false, nil
	}
	benefit, _ := grant.get("benefit")
	bid, err := benefit.get("id")
	if err != nil {
		return false, err
	}
	if !strictEqual(bid, gbenefitID) {
		return false, nil
	}
	btype, _ := benefit.get("type")
	if !strictEqual(btype, defined("meter_credit")) {
		return false, nil
	}
	properties, _ := benefit.get("properties")
	meter, err := properties.get("meter_id")
	if err != nil {
		return false, err
	}
	return strictEqual(meter, defined(billing.MeterID)), nil
}

func orderSource(order, orderID jv, customerID string) (string, error) {
	id, err := order.get("id")
	if err != nil {
		return "", err
	}
	customer, _ := order.get("customer_id")
	paid, _ := order.get("paid")
	subscription, _ := order.get("subscription_id")
	if !strictEqual(id, orderID) || !strictEqual(customer, defined(customerID)) || !paid.truthy() || subscription.truthy() {
		return "", nil
	}
	product, _ := order.get("product_id")
	productID, isString := product.v.(string)
	metadata, _ := order.get("metadata")
	source := metadata.opt("source")
	if source.ok && source.v == "dimabot_gift_fulfillment" {
		giftID, _ := metadata.get("gift_id")
		total, _ := order.get("total_amount")
		if _, ok := textID(giftID); ok && isString && slices.Contains(GiftFulfillmentProductIDs, productID) && strictEqual(total, defined(0.0)) {
			return "gifted_credits", nil
		}
	}
	if isString && slices.Contains(CreditPackProductIDs, productID) && !(source.ok && source.v == "dimabot_gift_fulfillment") {
		return "purchased_pack", nil
	}
	return "", nil
}

// polarCreditSourceReads loads the customer's whole grant list once per sync
// (Polar has no get-by-ID for grants) and orders one at a time.
type polarCreditSourceReads struct {
	client     *billing.Client
	customerID string
	once       sync.Once
	grants     map[string]any
	err        error
}

// NewPolarCreditSourceReads reads grants and orders through billing.Client.
func NewPolarCreditSourceReads(client *billing.Client, customerID string) CreditSourceReads {
	return &polarCreditSourceReads{client: client, customerID: customerID}
}

func (r *polarCreditSourceReads) Grant(ctx context.Context, id string) (any, bool, error) {
	r.once.Do(func() { r.grants, r.err = r.listGrants(ctx) })
	if r.err != nil {
		return nil, false, r.err
	}
	grant, ok := r.grants[id]
	return grant, ok, nil
}

func (r *polarCreditSourceReads) listGrants(ctx context.Context) (map[string]any, error) {
	result := map[string]any{}
	for page := 1; page <= 100; page++ {
		query := "customer_id=" + formEncode(r.customerID) + "&limit=100&page=" + strconv.Itoa(page) + "&sorting=-created_at"
		pageCtx, cancel := context.WithTimeout(ctx, polarLookupTimeout)
		var body any
		err := r.client.Request(pageCtx, http.MethodGet, "/v1/benefit-grants/?"+query, nil, &body)
		if err != nil {
			err = polarError(pageCtx, "Polar benefit grant list", err)
		}
		cancel()
		if err != nil {
			return nil, err
		}
		items, ok := defined(body).opt("items").v.([]any)
		if !ok {
			return nil, errTypeError
		}
		for _, item := range items {
			id, err := defined(item).get("id")
			if err != nil {
				return nil, err
			}
			if s, isString := id.v.(string); isString {
				result[s] = item
			}
		}
		maxPage, isNumber := defined(body).opt("pagination").opt("max_page").v.(float64)
		if isNumber && float64(page) >= maxPage || !isNumber && len(items) < 100 {
			return result, nil
		}
	}
	return nil, errors.New("Credit source grant history is too large")
}

func (r *polarCreditSourceReads) Order(ctx context.Context, id string) (any, error) {
	orderCtx, cancel := context.WithTimeout(ctx, polarLookupTimeout)
	defer cancel()
	var body any
	if err := r.client.Request(orderCtx, http.MethodGet, "/v1/orders/"+encodeURIComponent(id), nil, &body); err != nil {
		return nil, polarError(orderCtx, "Polar order lookup", err)
	}
	return body, nil
}
