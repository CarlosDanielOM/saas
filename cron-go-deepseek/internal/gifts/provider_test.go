package gifts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"dimacron/internal/platform"
)

type stubDoer func(*http.Request) (*http.Response, error)

func (f stubDoer) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestGiftPolarRequestConfigurationAndProviderErrors(t *testing.T) {
	t.Run("missing token fails before any HTTP call", func(t *testing.T) {
		called := false
		env := &platform.Env{Vars: platform.MapVars{}, HTTP: stubDoer(func(*http.Request) (*http.Response, error) {
			called = true
			return testResponse(200, `{}`), nil
		})}
		var out map[string]any
		err := giftPolarRequest(context.Background(), env, http.MethodGet, "/v1/products/x", nil, nil, &out)
		if err == nil || err.Error() != "Gift provider is not configured" {
			t.Fatalf("err = %v, want missing configuration", err)
		}
		if called {
			t.Fatal("HTTP called without token")
		}
	})

	t.Run("transport error is connection interrupted", func(t *testing.T) {
		env := &platform.Env{
			Vars: platform.MapVars{"POLARSH_OAT": "dummy-token"},
			HTTP: stubDoer(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("offline")
			}),
		}
		var out map[string]any
		err := giftPolarRequest(context.Background(), env, http.MethodGet, "/v1/products/x", nil, nil, &out)
		if err == nil || err.Error() != "Gift provider connection interrupted" {
			t.Fatalf("err = %v, want connection interrupted", err)
		}
	})

	t.Run("non-2xx preserves status and never leaks body", func(t *testing.T) {
		secretBody := `{"detail":"secret@example.invalid polar_c_secret"}`
		env := &platform.Env{
			Vars: platform.MapVars{"POLARSH_OAT": "dummy-token"},
			HTTP: stubDoer(func(*http.Request) (*http.Response, error) {
				return testResponse(503, secretBody), nil
			}),
		}
		var out map[string]any
		err := giftPolarRequest(context.Background(), env, http.MethodGet, "/v1/orders/x", nil, nil, &out)
		var providerErr *GiftProviderError
		if !errors.As(err, &providerErr) || providerErr.Status != 503 {
			t.Fatalf("err = %#v, want GiftProviderError 503", err)
		}
		if err.Error() != "Gift provider request failed (503)" {
			t.Fatalf("message = %q", err.Error())
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("error leaked provider body: %v", err)
		}
	})

	t.Run("redirect response fails like fetch redirect error", func(t *testing.T) {
		env := &platform.Env{
			Vars: platform.MapVars{"POLARSH_OAT": "dummy-token"},
			HTTP: stubDoer(func(*http.Request) (*http.Response, error) {
				return testResponse(302, `{}`), nil
			}),
		}
		var out map[string]any
		err := giftPolarRequest(context.Background(), env, http.MethodGet, "/v1/orders/x", nil, nil, &out)
		if err == nil || err.Error() != "Gift provider connection interrupted" {
			t.Fatalf("err = %v, want connection interrupted", err)
		}
	})

	t.Run("invalid and empty JSON responses fail", func(t *testing.T) {
		for _, body := range []string{"{", ""} {
			env := &platform.Env{
				Vars: platform.MapVars{"POLARSH_OAT": "dummy-token"},
				HTTP: stubDoer(func(*http.Request) (*http.Response, error) {
					return testResponse(200, body), nil
				}),
			}
			var out map[string]any
			if err := giftPolarRequest(context.Background(), env, http.MethodGet, "/v1/products/x", nil, nil, &out); err == nil {
				t.Fatalf("body %q: expected JSON error", body)
			}
		}
	})
}

func TestGiftPolarRequestRoutingHeadersAndUTF8Body(t *testing.T) {
	var got *http.Request
	var gotBody []byte
	env := &platform.Env{
		Vars: platform.MapVars{
			"POLARSH_OAT":          "dummy-token",
			"POLARSH_API_BASE_URL": "https://sandbox-api.polar.sh/",
			"POLARSH_ENVIRONMENT":  "production",
		},
		HTTP: stubDoer(func(req *http.Request) (*http.Response, error) {
			got = req
			gotBody, _ = io.ReadAll(req.Body)
			return testResponse(201, `{"id":"co_1","status":"open","url":"https://polar.sh/checkout/co_1","metadata":{"recipient_name":"Ñandú 😀"}}`), nil
		}),
	}
	var out GiftCheckout
	err := giftPolarRequest(context.Background(), env, http.MethodPost, "/v1/checkouts/",
		map[string]any{
			"products":      []string{"6e0c530d-affc-44be-a51b-e11453ef1fa7"},
			"customer_name": "Ñandú 😀 créditos",
			"html_probe":    "a<b>",
			"credits":       40000,
		},
		map[string]string{"Idempotency-Key": "gift-purchase:abc"}, &out)
	if err != nil {
		t.Fatalf("request error: %v", err)
	}
	if got.URL.Scheme+"://"+got.URL.Host != "https://sandbox-api.polar.sh" || got.URL.Path != "/v1/checkouts/" {
		t.Fatalf("URL = %s", got.URL.String())
	}
	if got.Method != http.MethodPost || got.Header.Get("Authorization") != "Bearer dummy-token" {
		t.Fatalf("method/auth = %s %q", got.Method, got.Header.Get("Authorization"))
	}
	if got.Header.Get("Content-Type") != "application/json" || got.Header.Get("Idempotency-Key") != "gift-purchase:abc" {
		t.Fatalf("headers = %+v", got.Header)
	}
	if !utf8.Valid(gotBody) {
		t.Fatalf("body is not valid UTF-8: %q", gotBody)
	}
	if !strings.Contains(string(gotBody), "Ñandú 😀 créditos") {
		t.Fatalf("body did not preserve UTF-8 text: %s", gotBody)
	}
	if !strings.Contains(string(gotBody), "a<b>") {
		t.Fatalf("body escaped HTML characters: %s", gotBody)
	}
	if got.Header.Get("Content-Length") == "" && len(gotBody) == 0 {
		t.Fatal("expected JSON request body")
	}
	if out.ID != "co_1" || out.Status != "open" || out.Metadata["recipient_name"] != "Ñandú 😀" {
		t.Fatalf("decoded checkout = %+v", out)
	}
}

func TestGiftPolarRequestNilHTTPAndInvalidSuccessFail(t *testing.T) {
	t.Run("nil HTTP doer is connection interrupted", func(t *testing.T) {
		env := &platform.Env{Vars: platform.MapVars{"POLARSH_OAT": "dummy-token"}}
		var out GiftOrder
		err := giftPolarRequest(context.Background(), env, http.MethodGet, "/v1/orders/x", nil, nil, &out)
		if err == nil || err.Error() != "Gift provider connection interrupted" {
			t.Fatalf("err = %v, want connection interrupted", err)
		}
	})

	t.Run("provider methods reject empty and malformed success bodies", func(t *testing.T) {
		for _, body := range []string{"", "   \n", "{"} {
			env := &platform.Env{
				Vars: platform.MapVars{"POLARSH_OAT": "dummy-token"},
				HTTP: stubDoer(func(*http.Request) (*http.Response, error) {
					return testResponse(200, body), nil
				}),
			}
			provider := newPolarProvider(env)
			if _, err := provider.GetOrder(context.Background(), "order-1"); err == nil {
				t.Fatalf("GetOrder body %q was accepted", body)
			}
			// ConfirmCheckout decodes no value, but still requires valid JSON like
			// response.json() in the baseline.
			if err := provider.ConfirmCheckout(context.Background(), "secret"); err == nil {
				t.Fatalf("ConfirmCheckout body %q was accepted", body)
			}
		}
	})
}

func TestProviderMethodsUseExactPathsAndQueries(t *testing.T) {
	var requests []*http.Request
	bodies := map[string]string{}
	env := &platform.Env{
		Vars: platform.MapVars{"POLARSH_OAT": "dummy-token", "POLARSH_ENVIRONMENT": "sandbox"},
		HTTP: stubDoer(func(req *http.Request) (*http.Response, error) {
			requests = append(requests, req)
			if req.Body != nil {
				data, _ := io.ReadAll(req.Body)
				bodies[req.URL.Path] = string(data)
			}
			switch {
			case strings.HasSuffix(req.URL.Path, "/confirm"):
				return testResponse(200, `{"id":"co_1","status":"confirmed"}`), nil
			case req.URL.Path == "/v1/checkouts/":
				return testResponse(200, `{"items":[{"id":"co_1","metadata":{"gift_id":"gift-😀"}}],"pagination":{"max_page":2}}`), nil
			case req.URL.Path == "/v1/orders/":
				return testResponse(200, `{"items":[{"id":"ord_1","paid":true}],"pagination":{"max_page":1}}`), nil
			case req.URL.Path == "/v1/benefit-grants/":
				return testResponse(200, `{"items":[{"id":"grant_1","customer_id":"cust","benefit_id":"ben","is_granted":true}],"pagination":{"max_page":1}}`), nil
			default:
				return testResponse(200, `{"id":"thing"}`), nil
			}
		}),
	}
	provider := newPolarProvider(env)
	checkoutPage, err := provider.ListCheckouts(context.Background(), "prod-1", "user-1", 2)
	if err != nil || len(checkoutPage.Items) != 1 || checkoutPage.Items[0].Metadata["gift_id"] != "gift-😀" {
		t.Fatalf("checkouts = %+v, err %v", checkoutPage, err)
	}
	req := requests[len(requests)-1]
	if req.URL.Host != "sandbox-api.polar.sh" {
		t.Fatalf("host = %s, want sandbox", req.URL.Host)
	}
	query := req.URL.Query()
	if query.Get("product_id") != "prod-1" || query.Get("external_customer_id") != "user-1" ||
		query.Get("limit") != "100" || query.Get("page") != "2" || query.Get("sorting") != "-created_at" {
		t.Fatalf("checkout query = %v", query)
	}
	orderPage, err := provider.ListOrders(context.Background(), "co/1")
	if err != nil || len(orderPage.Items) != 1 || orderPage.Items[0].ID != "ord_1" {
		t.Fatalf("orders = %+v, err %v", orderPage, err)
	}
	orderReq := requests[len(requests)-1]
	if orderReq.URL.Query().Get("checkout_id") != "co/1" || orderReq.URL.Query().Get("limit") != "2" {
		t.Fatalf("order query = %v", orderReq.URL.Query())
	}
	grantPage, err := provider.ListGrants(context.Background(), "cust-ñ", 3)
	if err != nil || len(grantPage.Items) != 1 || grantPage.Items[0].ID != "grant_1" {
		t.Fatalf("grants = %+v, err %v", grantPage, err)
	}
	grantReq := requests[len(requests)-1]
	if grantReq.URL.Query().Get("customer_id") != "cust-ñ" || grantReq.URL.Query().Get("page") != "3" {
		t.Fatalf("grant query = %v", grantReq.URL.Query())
	}
	if err := provider.ConfirmCheckout(context.Background(), "polar_c_ñ😀/x"); err != nil {
		t.Fatalf("ConfirmCheckout error: %v", err)
	}
	confirmReq := requests[len(requests)-1]
	if confirmReq.URL.EscapedPath() != "/v1/checkouts/client/polar_c_%C3%B1%F0%9F%98%80%2Fx/confirm" {
		t.Fatalf("confirm path = %s", confirmReq.URL.EscapedPath())
	}
	if confirmReq.Method != http.MethodPost || bodies[confirmReq.URL.Path] != "{}" {
		t.Fatalf("confirm method/body = %s %q", confirmReq.Method, bodies[confirmReq.URL.Path])
	}
}
