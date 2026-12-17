package polarevents

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"dimacron/internal/domain"
)

func TestClientGetCustomerStateParsesProviderWireAndEncodesPath(t *testing.T) {
	doer := &fakeDoer{handler: func(call recordedHTTPCall) (int, string, error) {
		return 200, `{
			"id":"customer-1",
			"active_subscriptions":[{
				"id":"sub-1","product_id":"` + domain.PolarProductProID + `","status":"trialing",
				"current_period_end":"2026-10-04T12:00:00.123456+02:00",
				"ends_at":null,"trial_start":"2026-08-01T00:00:00Z","trial_end":"2026-10-04T10:00:00Z"
			}],
			"granted_benefits":[{"id":"grant-1","benefit_id":"benefit-1"}],
			"active_meters":[]
		}`, nil
	}}
	client := New(testPolarEnv(doer, nil))
	state, err := client.GetCustomerState(context.Background(), "cust/é😀")
	if err != nil {
		t.Fatalf("GetCustomerState: %v", err)
	}
	if state.ID != "customer-1" || len(state.ActiveSubscriptions) != 1 || len(state.GrantedBenefits) != 1 {
		t.Fatalf("state = %+v", state)
	}
	subscription := state.ActiveSubscriptions[0]
	if subscription.ID != "sub-1" || subscription.ProductID != domain.PolarProductProID ||
		subscription.Status != "trialing" || subscription.CurrentPeriodEnd == nil ||
		subscription.CurrentPeriodEnd.Format("2006-01-02T15:04:05.000Z") != "2026-10-04T10:00:00.123Z" ||
		subscription.TrialStart == nil || subscription.TrialEnd == nil || subscription.EndsAt != nil {
		t.Fatalf("subscription = %+v", subscription)
	}
	calls := doer.recorded()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	wantURL := "http://polar.test/v1/customers/cust%2F%C3%A9%F0%9F%98%80/state"
	if calls[0].Method != "GET" || calls[0].URL != wantURL || calls[0].Auth != "Bearer test-token" {
		t.Fatalf("call = %+v", calls[0])
	}
}

func TestClientGetCustomerStateProviderAndMalformedErrors(t *testing.T) {
	for name, handler := range map[string]func(recordedHTTPCall) (int, string, error){
		"status": func(recordedHTTPCall) (int, string, error) { return 503, `{"detail":"down"}`, nil },
		"json":   func(recordedHTTPCall) (int, string, error) { return 200, `{"id":`, nil },
		"type": func(recordedHTTPCall) (int, string, error) {
			return 200, `{"id":"customer-1","active_subscriptions":{},"granted_benefits":[]}`, nil
		},
	} {
		doer := &fakeDoer{handler: func(call recordedHTTPCall) (int, string, error) { return handler(call) }}
		_, err := New(testPolarEnv(doer, nil)).GetCustomerState(context.Background(), "customer-1")
		if err == nil {
			t.Fatalf("%s: error expected", name)
		}
		if name == "status" && !strings.Contains(err.Error(), "503") {
			t.Fatalf("status error = %v", err)
		}
	}
	// Missing arrays leave nil slices so the resolver's fail-closed guard
	// classifies the state instead of treating omitted lists as empty.
	doer := &fakeDoer{handler: func(recordedHTTPCall) (int, string, error) {
		return 200, `{"id":"customer-1"}`, nil
	}}
	state, err := New(testPolarEnv(doer, nil)).GetCustomerState(context.Background(), "customer-1")
	if err != nil {
		t.Fatalf("minimal state parse: %v", err)
	}
	if state.ActiveSubscriptions != nil || state.GrantedBenefits != nil {
		t.Fatalf("missing arrays became non-nil: %+v", state)
	}
	if _, err := domain.ResolvePolarEntitledPlan(context.Background(), state, "customer-1", testNow(), nil); err == nil {
		t.Fatal("minimal state must fail closed in resolver")
	}
}

func TestClientGraceSubscriptionsFiltersScopePaginatesAndFetchesSubscriptions(t *testing.T) {
	doer := &fakeDoer{}
	doer.handler = func(call recordedHTTPCall) (int, string, error) {
		parsed, err := url.Parse(call.URL)
		if err != nil {
			return 0, "", err
		}
		switch parsed.Path {
		case "/v1/benefit-grants/":
			query := parsed.Query()
			if query.Get("customer_id") != "customer-é😀" || query.Get("is_granted") != "true" ||
				query.Get("limit") != "100" {
				return 400, "", fmt.Errorf("bad query %s", parsed.RawQuery)
			}
			if query.Get("page") == "1" {
				return 200, `{
					"items":[
						{"id":"g1","benefit_id":"b1","customer_id":"customer-é😀","is_granted":true,"is_revoked":false,"subscription_id":"sub-1"},
						{"id":"g-wrong-benefit","benefit_id":"other","customer_id":"customer-é😀","is_granted":true,"is_revoked":false,"subscription_id":"sub-x"},
						{"id":"g-other-customer","benefit_id":"b2","customer_id":"other","is_granted":true,"is_revoked":false,"subscription_id":"sub-x"},
						{"id":"g-revoked","benefit_id":"b2","customer_id":"customer-é😀","is_granted":true,"is_revoked":true,"subscription_id":"sub-x"},
						{"id":"g-not-granted","benefit_id":"b2","customer_id":"customer-é😀","is_granted":false,"is_revoked":false,"subscription_id":"sub-x"},
						{"id":"g-one-time","benefit_id":"b2","customer_id":"customer-é😀","is_granted":true,"is_revoked":false,"subscription_id":null},
						{"id":"g2","benefit_id":"b2","customer_id":"customer-é😀","is_granted":true,"is_revoked":false,"subscription_id":"sub-2"}
					],
					"pagination":{"total_count":7,"max_page":2}
				}`, nil
			}
			return 200, `{
				"items":[
					{"id":"g1","benefit_id":"b1","customer_id":"customer-é😀","is_granted":true,"is_revoked":false,"subscription_id":"sub-1"},
					{"id":"g3","benefit_id":"b3","customer_id":"customer-é😀","is_granted":true,"is_revoked":false,"subscription_id":"sub-3"}
				],
				"pagination":{"total_count":2,"max_page":2}
			}`, nil
		case "/v1/subscriptions/sub-1":
			return 200, `{"id":"sub-1","customer_id":"customer-é😀","product_id":"` + domain.PolarProductPremiumID + `","status":"past_due","current_period_end":"2026-11-01T00:00:00Z"}`, nil
		case "/v1/subscriptions/sub-2":
			return 200, `{"id":"sub-2","customer_id":"customer-é😀","product_id":"` + domain.PolarProductProID + `","status":"past_due","ends_at":null}`, nil
		case "/v1/subscriptions/sub-3":
			return 200, `{"id":"sub-3","customer_id":"customer-é😀","product_id":"` + domain.PolarProductPremiumID + `","status":"active"}`, nil
		default:
			return 404, `{"detail":"not found"}`, nil
		}
	}
	client := New(testPolarEnv(doer, nil))
	subscriptions, err := client.GetGraceSubscriptions(context.Background(), "customer-é😀", []domain.PolarEntitlementGrant{
		{ID: "g1", BenefitID: "b1"},
		{ID: "g2", BenefitID: "b2"},
		{ID: "g3", BenefitID: "b3"},
	})
	if err != nil {
		t.Fatalf("GetGraceSubscriptions: %v", err)
	}
	if len(subscriptions) != 3 {
		t.Fatalf("subscriptions = %+v", subscriptions)
	}
	ids := []string{subscriptions[0].ID, subscriptions[1].ID, subscriptions[2].ID}
	if strings.Join(ids, ",") != "sub-1,sub-2,sub-3" {
		t.Fatalf("order = %v", ids)
	}
	if subscriptions[0].CustomerID != "customer-é😀" || subscriptions[0].CurrentPeriodEnd == nil ||
		subscriptions[0].Status != "past_due" || subscriptions[1].ProductID != domain.PolarProductProID {
		t.Fatalf("parsed = %+v", subscriptions)
	}
	calls := doer.recorded()
	if len(calls) != 5 { // two grant pages + three subscriptions
		t.Fatalf("calls = %d: %+v", len(calls), calls)
	}
	for _, call := range calls {
		if call.Auth != "Bearer test-token" {
			t.Fatalf("missing auth: %+v", call)
		}
	}
}

func TestClientGraceSubscriptionsBoundsAndProviderFailures(t *testing.T) {
	doer := &fakeDoer{}
	doer.handler = func(call recordedHTTPCall) (int, string, error) {
		parsed, _ := url.Parse(call.URL)
		if parsed.Path != "/v1/benefit-grants/" {
			return 404, `{}`, nil
		}
		page := parsed.Query().Get("page")
		return 200, fmt.Sprintf(`{"items":[],"pagination":{"total_count":0,"max_page":6},"page":%q}`, page), nil
	}
	client := New(testPolarEnv(doer, nil))
	_, err := client.GetGraceSubscriptions(context.Background(), "customer", []domain.PolarEntitlementGrant{{ID: "g", BenefitID: "b"}})
	if err == nil || !strings.Contains(err.Error(), "bounded scope") {
		t.Fatalf("page bound error = %v", err)
	}
	if len(doer.recorded()) != 5 {
		t.Fatalf("grant page calls = %d, want 5", len(doer.recorded()))
	}

	var items []string
	var grants []domain.PolarEntitlementGrant
	for i := 0; i < 21; i++ {
		items = append(items, fmt.Sprintf(
			`{"id":"g%d","benefit_id":"b%d","customer_id":"c","is_granted":true,"is_revoked":false,"subscription_id":"s%d"}`,
			i, i, i))
		grants = append(grants, domain.PolarEntitlementGrant{
			ID: fmt.Sprintf("g%d", i), BenefitID: fmt.Sprintf("b%d", i),
		})
	}
	doer = &fakeDoer{handler: func(call recordedHTTPCall) (int, string, error) {
		return 200, `{"items":[` + strings.Join(items, ",") + `],"pagination":{"total_count":21,"max_page":1}}`, nil
	}}
	_, err = New(testPolarEnv(doer, nil)).GetGraceSubscriptions(context.Background(), "c", grants)
	if err == nil || !strings.Contains(err.Error(), "bounded scope") {
		t.Fatalf("subscription bound error = %v", err)
	}

	doer = &fakeDoer{handler: func(call recordedHTTPCall) (int, string, error) {
		return 500, `{"detail":"provider"}`, nil
	}}
	if _, err := New(testPolarEnv(doer, nil)).GetGraceSubscriptions(context.Background(), "c", []domain.PolarEntitlementGrant{{ID: "g", BenefitID: "b"}}); err == nil ||
		!strings.Contains(err.Error(), "500") {
		t.Fatalf("provider error = %v", err)
	}

	badResponses := []string{
		`{"items":{}}`,
		`{"items":[],"pagination":{}}`,
		`{"items":[],"pagination":{"max_page":-1}}`,
		`{"items":[{"id":"g","benefit_id":"b","customer_id":"c","is_granted":true,"is_revoked":false}],"pagination":{"max_page":1}}`,
	}
	for _, body := range badResponses {
		doer = &fakeDoer{handler: func(call recordedHTTPCall) (int, string, error) { return 200, body, nil }}
		if _, err := New(testPolarEnv(doer, nil)).GetGraceSubscriptions(context.Background(), "c", nil); err == nil {
			t.Fatalf("malformed response accepted: %s", body)
		}
	}

	// Subscription-list errors propagate rather than skipping grace.
	doer = &fakeDoer{}
	doer.handler = func(call recordedHTTPCall) (int, string, error) {
		parsed, _ := url.Parse(call.URL)
		if parsed.Path == "/v1/benefit-grants/" {
			return 200, `{"items":[{"id":"g","benefit_id":"b","customer_id":"c","is_granted":true,"is_revoked":false,"subscription_id":"s"}],"pagination":{"max_page":1}}`, nil
		}
		return 500, `{"detail":"failed"}`, nil
	}
	if _, err := New(testPolarEnv(doer, nil)).GetGraceSubscriptions(context.Background(), "c", []domain.PolarEntitlementGrant{{ID: "g", BenefitID: "b"}}); err == nil ||
		!strings.Contains(err.Error(), "500") {
		t.Fatalf("subscription get error = %v", err)
	}
}

func testNow() time.Time { return time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC) }
