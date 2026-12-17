package usage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"dimacron/internal/platform"
	"dimacron/internal/polarhttp"
)

func testPolarVars() platform.MapVars {
	return platform.MapVars{
		"POLARSH_OAT":          "test-token",
		"POLARSH_API_BASE_URL": "http://127.0.0.1:9999",
	}
}

func TestPolarHTTPListEventsDecodesSnakePaginationAndQuery(t *testing.T) {
	var seen *http.Request
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		seen = req
		body := `{"items":[{"id":"event-1","name":"ai_usage","source":"user","timestamp":"2026-09-19T12:00:00.000Z","metadata":{"credits":10}}],"pagination":{"total_count":1,"max_page":1}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	client := NewPolarHTTP(doer, testPolarVars())
	page, err := client.ListUsageEvents(context.Background(), PolarEventsListRequest{
		CustomerID: "cust-ñ", Name: "ai_usage", Source: "user",
		StartTimestamp: testTime("2026-09-18T00:00:00Z"), EndTimestamp: testTime("2026-09-20T00:00:00Z"),
		Page: 2, Limit: 100, Sorting: []string{"-timestamp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == nil || seen.URL.Path != "/v1/events/" || seen.Header.Get("Authorization") != "Bearer test-token" {
		t.Fatalf("unexpected request %#v", seen)
	}
	query := seen.URL.Query()
	if query.Get("page") != "2" || query.Get("limit") != "100" || query.Get("sorting") != "-timestamp" ||
		query.Get("name") != "ai_usage" || query.Get("source") != "user" ||
		seen.URL.Query().Get("customer_id") != "cust-ñ" {
		t.Fatalf("unexpected query %s", seen.URL.RawQuery)
	}
	if page.Pagination.MaxPage == nil || *page.Pagination.MaxPage != 1 ||
		page.Pagination.TotalCount == nil || *page.Pagination.TotalCount != 1 || len(page.Items) != 1 {
		t.Fatalf("unexpected page %#v", page)
	}
	// URL decoding preserves the original UTF-8 customer ID.
	decoded, _ := url.QueryUnescape(seen.URL.RawQuery)
	if !strings.Contains(decoded, "customer_id=cust-ñ") {
		t.Fatalf("query did not preserve UTF-8: %s", decoded)
	}
}

func TestPolarHTTPProviderErrorsArePreserved(t *testing.T) {
	statusErrDoer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{"error":"down"}`)), Header: http.Header{}}, nil
	})
	client := NewPolarHTTP(statusErrDoer, testPolarVars())
	_, err := client.ListUsageEvents(context.Background(), PolarEventsListRequest{CustomerID: "c", Name: "ai_usage", Source: "user"})
	var httpErr *PolarHTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 503 || !strings.Contains(err.Error(), "503") {
		t.Fatalf("expected PolarHTTPError 503, got %v", err)
	}
	if _, err := client.GetCustomerStateRaw(context.Background(), "customer-1"); !errors.As(err, &httpErr) || httpErr.Status != 503 {
		t.Fatalf("state error not preserved: %v", err)
	}
	var giftErr *GiftProviderError
	if err := client.GiftRequest(context.Background(), http.MethodGet, "/v1/orders/1", nil, &struct{}{}); !errors.As(err, &giftErr) || giftErr.Status != 503 {
		t.Fatalf("gift status error not preserved: %v", err)
	}

	networkErr := errors.New("connection refused")
	networkDoer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return nil, networkErr
	})
	client = NewPolarHTTP(networkDoer, testPolarVars())
	_, err = client.ListUsageEvents(context.Background(), PolarEventsListRequest{CustomerID: "c", Name: "ai_usage", Source: "user"})
	if !errors.Is(err, networkErr) {
		t.Fatalf("network provider error not preserved: %v", err)
	}
	giftNetwork := client.GiftRequest(context.Background(), http.MethodGet, "/v1/orders/1", nil, &struct{}{})
	if giftNetwork == nil || giftNetwork.Error() != "Gift provider connection interrupted" {
		t.Fatalf("unexpected gift network error %v", giftNetwork)
	}
}

func TestPolarHTTPCustomerStatePeriods(t *testing.T) {
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"id":"customer-1","active_subscriptions":[{"status":"active","current_period_start":"2026-09-07T10:00:00Z","current_period_end":"2026-10-07T10:00:00Z"}]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	client := NewPolarHTTP(doer, testPolarVars())
	state, err := client.GetCustomerState(context.Background(), "customer-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ActiveSubscriptions) != 1 || state.ActiveSubscriptions[0].Status == nil ||
		*state.ActiveSubscriptions[0].Status != "active" ||
		state.ActiveSubscriptions[0].CurrentPeriodStart != "2026-09-07T10:00:00Z" {
		t.Fatalf("unexpected state %#v", state)
	}
}

func TestPolarHTTPNilDoerNeverFallsBack(t *testing.T) {
	client := NewPolarHTTP(nil, testPolarVars())
	_, err := client.ListUsageEvents(context.Background(), PolarEventsListRequest{CustomerID: "c", Name: "ai_usage", Source: "user"})
	if !errors.Is(err, polarhttp.ErrNoClient) {
		t.Fatalf("ListUsageEvents nil doer err = %v, want ErrNoClient", err)
	}
	if err := client.GiftRequest(context.Background(), http.MethodGet, "/v1/orders/1", nil, &struct{}{}); err == nil ||
		err.Error() != "Gift provider connection interrupted" {
		t.Fatalf("GiftRequest nil doer err = %v, want connection interrupted", err)
	}
}

func TestPolarHTTPGiftRedirectErrorAndInvalidSuccess(t *testing.T) {
	redirect := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://evil.example/collect"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"redirected"}`)),
		}, nil
	})
	client := NewPolarHTTP(redirect, testPolarVars())
	var order CreditOrder
	err := client.GiftRequest(context.Background(), http.MethodGet, "/v1/orders/order-1", nil, &order)
	if err == nil || err.Error() != "Gift provider connection interrupted" {
		t.Fatalf("GiftRequest 302 err = %v, want connection interrupted", err)
	}
	var statusErr *GiftProviderError
	if errors.As(err, &statusErr) {
		t.Fatalf("redirect must not become GiftProviderError: %v", err)
	}

	for _, body := range []string{"", "   \n", "{"} {
		empty := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
		})
		client := NewPolarHTTP(empty, testPolarVars())
		if err := client.GiftRequest(context.Background(), http.MethodGet, "/v1/orders/order-1", nil, &order); err == nil {
			t.Fatalf("GiftRequest body %q accepted", body)
		}
		if body != "{" {
			if err := client.GiftRequest(context.Background(), http.MethodGet, "/v1/orders/order-1", nil, &order); !errors.Is(err, polarhttp.ErrEmptyResponse) {
				t.Fatalf("GiftRequest body %q err = %v, want empty JSON error", body, err)
			}
		}
		if _, err := client.ListUsageEvents(context.Background(), PolarEventsListRequest{CustomerID: "c", Name: "ai_usage", Source: "user"}); err == nil {
			t.Fatalf("ListUsageEvents body %q accepted", body)
		}
		if _, err := client.GetCustomerStateRaw(context.Background(), "customer-1"); err == nil {
			t.Fatalf("GetCustomerStateRaw body %q accepted", body)
		}
		if _, err := client.ReadPath(context.Background(), "/v1/events/"); err == nil {
			t.Fatalf("ReadPath body %q accepted", body)
		}
	}
}

func creditSourceEvents() []AiUsageEvent {
	return []AiUsageEvent{
		{
			"id": "credit-1", "name": "meter.credited", "source": "system", "timestamp": "2026-10-06T21:48:10Z",
			"metadata": map[string]any{
				"meter_id": AICreditsMeterID, "units": float64(1000), "rollover": true,
			},
		},
		{
			"id": "benefit-event-1", "name": "benefit.granted", "source": "system", "timestamp": "2026-10-06T21:48:11Z",
			"metadata": map[string]any{
				"benefit_type": "meter_credit", "benefit_grant_id": "grant-1", "benefit_id": "benefit-1",
			},
		},
	}
}

func TestPolarCreditSourceReadsRejectEmptyAndMalformedHTTPData(t *testing.T) {
	for _, body := range []string{"", "   ", "{"} {
		var paths []string
		doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			paths = append(paths, req.URL.Path)
			if req.Header.Get("Authorization") != "Bearer test-token" {
				t.Fatalf("missing auth on %s", req.URL.Path)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
		})
		client := NewPolarHTTP(doer, testPolarVars())
		reads := NewPolarCreditReads("customer-1", client)
		sources, err := ClassifyPolarCreditSources(context.Background(), "customer-1", creditSourceEvents(), reads)
		if err == nil {
			t.Fatalf("grant body %q accepted: %#v", body, sources)
		}
		if len(paths) != 1 || paths[0] != "/v1/benefit-grants/" {
			t.Fatalf("paths = %v, want grant list request only", paths)
		}
	}
}

func TestPolarCreditSourceReadsClassifyVerifiedGrantAndRejectBadOrder(t *testing.T) {
	meter := AICreditsMeterID
	units := 1000.0
	rollover := true
	subscriptionGrant := CreditGrant{
		ID: "grant-1", CustomerID: "customer-1", BenefitID: "benefit-1", SubscriptionID: strPtr("sub-1"),
		Benefit: CreditBenefit{ID: "benefit-1", Type: "meter_credit", Properties: CreditBenefitProperties{
			MeterID: &meter, Units: &units, Rollover: &rollover,
		}},
	}
	purchaseGrant := subscriptionGrant
	purchaseGrant.SubscriptionID = nil
	purchaseGrant.OrderID = strPtr("order-1")
	grantBody := func(grant CreditGrant) string {
		payload, err := marshalJSON(map[string]any{
			"items":      []CreditGrant{grant},
			"pagination": map[string]any{"max_page": 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(payload)
	}
	order := CreditOrder{
		ID: "order-1", CustomerID: "customer-1", ProductID: CreditPackDefinitions[0].ID,
		Paid: true, TotalAmount: 500, Metadata: map[string]any{"source": "dimabot_credit_store"},
	}
	orderBody, err := marshalJSON(order)
	if err != nil {
		t.Fatal(err)
	}

	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/v1/benefit-grants/":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(grantBody(subscriptionGrant))), Header: http.Header{}}, nil
		default:
			t.Fatalf("unexpected path %s", req.URL.Path)
			return nil, nil
		}
	})
	client := NewPolarHTTP(doer, testPolarVars())
	sources, err := ClassifyPolarCreditSources(context.Background(), "customer-1",
		creditSourceEvents(), NewPolarCreditReads("customer-1", client))
	if err != nil {
		t.Fatal(err)
	}
	if sources["credit-1"] != "subscription_credits" {
		t.Fatalf("subscription classification = %#v", sources)
	}

	for _, badOrder := range []string{"", "   ", "{"} {
		doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			body := string(orderBody)
			switch req.URL.Path {
			case "/v1/benefit-grants/":
				body = grantBody(purchaseGrant)
			case "/v1/orders/order-1":
				body = badOrder
			default:
				t.Fatalf("unexpected path %s", req.URL.Path)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
		})
		client := NewPolarHTTP(doer, testPolarVars())
		sources, err := ClassifyPolarCreditSources(context.Background(), "customer-1",
			creditSourceEvents(), NewPolarCreditReads("customer-1", client))
		if err == nil {
			t.Fatalf("order body %q accepted: %#v", badOrder, sources)
		}
	}

	validDoer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		body := string(orderBody)
		if req.URL.Path == "/v1/benefit-grants/" {
			body = grantBody(purchaseGrant)
		} else if req.URL.Path != "/v1/orders/order-1" {
			t.Fatalf("unexpected path %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	client = NewPolarHTTP(validDoer, testPolarVars())
	sources, err = ClassifyPolarCreditSources(context.Background(), "customer-1",
		creditSourceEvents(), NewPolarCreditReads("customer-1", client))
	if err != nil {
		t.Fatal(err)
	}
	if sources["credit-1"] != "purchased_pack" {
		t.Fatalf("purchase classification = %#v", sources)
	}
}
