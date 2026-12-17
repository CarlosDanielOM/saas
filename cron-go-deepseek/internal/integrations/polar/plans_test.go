package polar

import (
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testNowISO = "2026-12-17T00:00:00.000Z"
)

func testNow() time.Time {
	t, err := time.Parse(time.RFC3339Nano, testNowISO)
	if err != nil {
		panic(err)
	}
	return t
}

func dayOffset(days int) string {
	return testNow().Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339Nano)
}

func ptrTime(days int) *time.Time {
	value := testNow().Add(time.Duration(days) * 24 * time.Hour)
	return &value
}

func subscription(overrides retentionSubscription) retentionSubscription {
	base := retentionSubscription{
		id:               "sub-1",
		status:           "active",
		productID:        productIDPro,
		currentPeriodEnd: ptrTime(20),
	}
	if overrides.id != "" {
		base.id = overrides.id
	}
	if overrides.status != "" {
		base.status = overrides.status
	}
	if overrides.productID != "" {
		base.productID = overrides.productID
	}
	if overrides.endedAt != nil {
		base.endedAt = overrides.endedAt
	}
	if overrides.endsAt != nil {
		base.endsAt = overrides.endsAt
	}
	if overrides.currentPeriodEnd != nil {
		base.currentPeriodEnd = overrides.currentPeriodEnd
	}
	return base
}

func TestSubscriptionKeepsChatRetention(t *testing.T) {
	now := testNow()
	pastDay := now.Add(-24 * time.Hour)
	future := now.Add(24 * time.Hour)

	tests := []struct {
		name string
		sub  retentionSubscription
		want bool
	}{
		{"past due keeps tier", retentionSubscription{id: "s", status: "past_due", productID: productIDPro, currentPeriodEnd: &pastDay}, true},
		{"paying again active", retentionSubscription{id: "s", status: "active", productID: productIDPro, currentPeriodEnd: ptrTime(30)}, true},
		{"past due ended", retentionSubscription{id: "s", status: "past_due", productID: productIDPro, endedAt: &pastDay}, false},
		{"canceled ended", retentionSubscription{id: "s", status: "canceled", productID: productIDPro, endedAt: &pastDay, endsAt: &pastDay}, false},
		{"canceled period over", retentionSubscription{id: "s", status: "canceled", productID: productIDPro, endsAt: &pastDay, currentPeriodEnd: &pastDay}, false},
		{"active cancellation passed", retentionSubscription{id: "s", status: "active", productID: productIDPro, endsAt: &pastDay}, false},
		{"ended exactly now", retentionSubscription{id: "s", status: "active", productID: productIDPro, endedAt: &now}, false},
		{"unpaid", retentionSubscription{id: "s", status: "unpaid", productID: productIDPro}, false},
		{"incomplete", retentionSubscription{id: "s", status: "incomplete", productID: productIDPro}, false},
		{"incomplete expired", retentionSubscription{id: "s", status: "incomplete_expired", productID: productIDPro}, false},
		{"canceled with period end", retentionSubscription{id: "s", status: "canceled", productID: productIDPro, endsAt: ptrTime(5)}, true},
		{"canceled with current period", retentionSubscription{id: "s", status: "canceled", productID: productIDPro, currentPeriodEnd: ptrTime(5)}, true},
		{"active with future ends", retentionSubscription{id: "s", status: "active", productID: productIDPro, endsAt: &future}, true},
		{"trialing", retentionSubscription{id: "s", status: "trialing", productID: productIDPremium}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := subscriptionKeepsChatRetention(tt.sub, now); got != tt.want {
				t.Fatalf("got %v want %v", got, tt.want)
			}
		})
	}
}

func TestChatRetentionPlanFromSubscriptions(t *testing.T) {
	now := testNow()
	premium := subscription(retentionSubscription{id: "p", status: "active", productID: productIDPremium})
	pro := subscription(retentionSubscription{id: "pro", status: "past_due", productID: productIDPro})
	free := subscription(retentionSubscription{id: "f", status: "active", productID: productIDFree})
	if got := getChatRetentionPlanFromSubscriptions([]retentionSubscription{premium, pro}, now); got != "pro" {
		t.Fatalf("highest tier = %q", got)
	}
	if got := getChatRetentionPlanFromSubscriptions([]retentionSubscription{free}, now); got != "free" {
		t.Fatalf("free product tier = %q", got)
	}
	ended := subscription(retentionSubscription{id: "ended", status: "canceled", productID: productIDPro, endedAt: &now, endsAt: &now})
	if got := getChatRetentionPlanFromSubscriptions([]retentionSubscription{ended}, now); got != "free" {
		t.Fatalf("ended subscription tier = %q", got)
	}
}

func TestListRetentionSubscriptionsReadsEveryPage(t *testing.T) {
	env, _, httpClient, _, _ := defaultTestEnv()
	pages := map[string]string{
		"1": `{"items":[{"id":"a","status":"canceled","product_id":"` + productIDPro + `","ended_at":"` + dayOffset(-40) + `"}],"pagination":{"total_count":2,"max_page":2}}`,
		"2": `{"items":[{"id":"b","status":"past_due","product_id":"` + productIDPro + `","current_period_end":"` + dayOffset(-10) + `"}],"pagination":{"total_count":2,"max_page":2}}`,
	}
	httpClient.setHandler(func(call httpCall) (int, string, error) {
		parsed, err := url.Parse(call.URL)
		if err != nil {
			return 500, "", err
		}
		if parsed.Path != "/v1/subscriptions/" {
			return 500, "unexpected path", nil
		}
		if parsed.Query().Get("customer_id") != "customer-1" || parsed.Query().Get("limit") != "100" {
			return 500, "unexpected query", nil
		}
		if call.Auth != "Bearer test-token" || call.ContentType != "application/json" {
			return 500, "unexpected headers", nil
		}
		return 200, pages[parsed.Query().Get("page")], nil
	})
	client := New(env)
	subs, err := client.listRetentionSubscriptions(context.Background(), retentionLookup{customerID: "customer-1"})
	if err != nil {
		t.Fatalf("list error: %v", err)
	}
	if len(subs) != 2 || subs[0].id != "a" || subs[1].id != "b" {
		t.Fatalf("subscriptions = %#v", subs)
	}
	if got := getChatRetentionPlanFromSubscriptions(subs, testNow()); got != "pro" {
		t.Fatalf("plan = %q", got)
	}
	calls := httpClient.recorded()
	if len(calls) != 2 {
		t.Fatalf("pages requested = %d", len(calls))
	}
	if !strings.Contains(calls[0].URL, "page=1") || !strings.Contains(calls[1].URL, "page=2") {
		t.Fatalf("page URLs = %q, %q", calls[0].URL, calls[1].URL)
	}
}

func TestListRetentionSubscriptionsMalformedAndFailures(t *testing.T) {
	tests := []struct {
		name       string
		response   string
		httpStatus int
		wantErr    string
		wantStatus int
	}{
		{name: "items not array", response: `{"items":"no","pagination":{"max_page":1}}`, httpStatus: 200, wantErr: "malformed"},
		{name: "missing pagination", response: `{"items":[]}`, httpStatus: 200, wantErr: "malformed"},
		{name: "null max_page", response: `{"items":[{}],"pagination":{"max_page":null}}`, httpStatus: 200, wantErr: "malformed"},
		{name: "bad date", response: `{"items":[{"id":"a","status":"active","product_id":"` + productIDPro + `","ends_at":"not a date"}],"pagination":{"max_page":1}}`, httpStatus: 200, wantErr: "malformed"},
		{name: "missing id", response: `{"items":[{"status":"active","product_id":"` + productIDPro + `"}],"pagination":{"max_page":1}}`, httpStatus: 200, wantErr: "malformed"},
		{name: "http failure", response: "down", httpStatus: 503, wantErr: "", wantStatus: 503},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, _, httpClient, _, _ := defaultTestEnv()
			httpClient.setHandler(func(call httpCall) (int, string, error) {
				return tt.httpStatus, tt.response, nil
			})
			client := New(env)
			_, err := client.listRetentionSubscriptions(context.Background(), retentionLookup{customerID: "customer-1"})
			if err == nil {
				t.Fatal("expected error")
			}
			if tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want contains %q", err, tt.wantErr)
			}
			if tt.wantStatus != 0 && StatusCode(err) != tt.wantStatus {
				t.Fatalf("StatusCode(err) = %d, want %d", StatusCode(err), tt.wantStatus)
			}
		})
	}

	env, _, httpClient, _, _ := defaultTestEnv()
	httpClient.setHandler(func(call httpCall) (int, string, error) {
		return 200, `{"items":[],"pagination":{"max_page":11}}`, nil
	})
	client := New(env)
	_, err := client.listRetentionSubscriptions(context.Background(), retentionLookup{customerID: "customer-1"})
	if err == nil || !strings.Contains(err.Error(), "exceeded its page bound") {
		t.Fatalf("bound error = %v", err)
	}
	if len(httpClient.recorded()) != 10 {
		t.Fatalf("requests = %d, want 10", len(httpClient.recorded()))
	}
}

func TestResolveRetentionTierManualAndPolar(t *testing.T) {
	t.Run("no user is free", func(t *testing.T) {
		env, _, httpClient, _, _ := defaultTestEnv()
		client := New(env)
		client.findRetentionUser = func(context.Context, string) (*retentionUser, error) { return nil, nil }
		tier, err := client.RetentionTier(context.Background(), "channel")
		if err != nil || tier != "free" {
			t.Fatalf("tier=%q err=%v", tier, err)
		}
		if len(httpClient.recorded()) != 0 {
			t.Fatal("no Polar lookup for unknown user")
		}
	})

	t.Run("lookups external then customer and merges", func(t *testing.T) {
		env, _, httpClient, _, _ := defaultTestEnv()
		var queries []string
		httpClient.setHandler(func(call httpCall) (int, string, error) {
			parsed, _ := url.Parse(call.URL)
			query := parsed.Query()
			if query.Get("external_customer_id") != "" {
				queries = append(queries, "external:"+query.Get("external_customer_id"))
				return 200, `{"items":[{"id":"x","status":"past_due","product_id":"` + productIDPro + `"}],"pagination":{"max_page":1}}`, nil
			}
			queries = append(queries, "customer:"+query.Get("customer_id"))
			return 200, `{"items":[],"pagination":{"max_page":1}}`, nil
		})
		client := New(env)
		client.findRetentionUser = func(context.Context, string) (*retentionUser, error) {
			return &retentionUser{id: "mongo-user-2", planTier: "free", polarCustomerID: "customer-1"}, nil
		}
		tier, err := client.RetentionTier(context.Background(), "channel")
		if err != nil || tier != "pro" {
			t.Fatalf("tier=%q err=%v", tier, err)
		}
		if !reflect.DeepEqual(queries, []string{"external:mongo-user-2", "customer:customer-1"}) {
			t.Fatalf("queries = %#v", queries)
		}
	})

	t.Run("manual plan counts without a Polar-set event key", func(t *testing.T) {
		env, _, httpClient, _, _ := defaultTestEnv()
		client := New(env)
		client.findRetentionUser = func(context.Context, string) (*retentionUser, error) {
			return &retentionUser{id: "mongo-user-2", planTier: "pro", planTierUntil: ptrTime(3)}, nil
		}
		httpClient.setHandler(func(call httpCall) (int, string, error) {
			return 200, `{"items":[],"pagination":{"max_page":1}}`, nil
		})
		tier, err := client.RetentionTier(context.Background(), "channel")
		if err != nil || tier != "pro" {
			t.Fatalf("tier=%q err=%v", tier, err)
		}
	})

	t.Run("expired manual plan is free", func(t *testing.T) {
		env, _, _, _, _ := defaultTestEnv()
		client := New(env)
		client.findRetentionUser = func(context.Context, string) (*retentionUser, error) {
			return &retentionUser{planTier: "pro", planTierUntil: ptrTime(-1)}, nil
		}
		tier, err := client.RetentionTier(context.Background(), "channel")
		if err != nil || tier != "free" {
			t.Fatalf("tier=%q err=%v", tier, err)
		}
	})

	t.Run("Polar-set plan never overrides a live downgrade", func(t *testing.T) {
		env, _, httpClient, _, _ := defaultTestEnv()
		httpClient.setHandler(func(call httpCall) (int, string, error) {
			return 200, `{"items":[{"id":"s","status":"active","product_id":"` + productIDPremium + `","current_period_end":"` + dayOffset(20) + `"}],"pagination":{"max_page":1}}`, nil
		})
		client := New(env)
		client.findRetentionUser = func(context.Context, string) (*retentionUser, error) {
			return &retentionUser{id: "mongo-user-2", planTier: "pro", polarPlanEventKey: "polar-webhook:1"}, nil
		}
		tier, err := client.RetentionTier(context.Background(), "channel")
		if err != nil || tier != "premium" {
			t.Fatalf("tier=%q err=%v", tier, err)
		}
	})

	t.Run("Polar error is returned never free", func(t *testing.T) {
		env, _, httpClient, _, _ := defaultTestEnv()
		httpClient.setHandler(func(call httpCall) (int, string, error) {
			return 503, "down", nil
		})
		client := New(env)
		client.findRetentionUser = func(context.Context, string) (*retentionUser, error) {
			return &retentionUser{planTier: "free", polarCustomerID: "customer-down"}, nil
		}
		tier, err := client.RetentionTier(context.Background(), "channel")
		if err == nil || tier != "" || StatusCode(err) != 503 {
			t.Fatalf("tier=%q err=%v", tier, err)
		}
	})

	t.Run("missing Mongo client errors", func(t *testing.T) {
		env, _, _, _, _ := defaultTestEnv()
		client := New(env)
		tier, err := client.RetentionTier(context.Background(), "channel")
		if err == nil || tier != "" || !strings.Contains(err.Error(), "Mongo client is not configured") {
			t.Fatalf("tier=%q err=%v", tier, err)
		}
	})
}
