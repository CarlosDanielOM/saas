package polarhttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	httpx "dimacron/internal/adapters/http"
	"dimacron/internal/platform"
)

type stubDoer func(*http.Request) (*http.Response, error)

func (f stubDoer) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func testVars() platform.MapVars {
	return platform.MapVars{
		"POLARSH_OAT":          "dummy-token",
		"POLARSH_API_BASE_URL": "https://polar.test/",
	}
}

func TestBaseURLResolution(t *testing.T) {
	cases := []struct {
		name string
		vars platform.MapVars
		want string
	}{
		{"configured trailing slash", platform.MapVars{"POLARSH_API_BASE_URL": "https://polar.test/"}, "https://polar.test"},
		{"sandbox", platform.MapVars{"POLARSH_ENVIRONMENT": "sandbox"}, SandboxBaseURL},
		{"production", platform.MapVars{}, DefaultBaseURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BaseURL(tc.vars); got != tc.want {
				t.Fatalf("BaseURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDoCredentialConfigurationErrors(t *testing.T) {
	called := false
	doer := stubDoer(func(*http.Request) (*http.Response, error) {
		called = true
		return response(200, `{}`), nil
	})
	err := Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: platform.MapVars{}, Doer: doer, TokenError: "Gift provider is not configured",
	})
	var tokenErr *MissingTokenError
	if !errors.As(err, &tokenErr) || err.Error() != "Gift provider is not configured" {
		t.Fatalf("err = %v, want MissingTokenError", err)
	}
	if called {
		t.Fatal("doer called without token")
	}

	err = Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: testVars(), Doer: nil,
	})
	if !errors.Is(err, ErrNoClient) || !IsConnectionError(err) {
		t.Fatalf("nil doer err = %v, want ErrNoClient", err)
	}
	if strings.Contains(err.Error(), "dummy-token") {
		t.Fatalf("error leaked token: %v", err)
	}
}

func TestDoRejectsRedirectsInRedirectErrorMode(t *testing.T) {
	var closed bool
	doer := stubDoer(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://evil.example/collect"}},
			Body:       &trackingBody{Reader: strings.NewReader(`{"secret":"body"}`), closed: &closed},
		}, nil
	})
	err := Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: testVars(), Doer: doer, RejectRedirects: true,
	})
	if !errors.Is(err, ErrRedirect) || !IsConnectionError(err) {
		t.Fatalf("err = %v, want ErrRedirect", err)
	}
	if !closed {
		t.Fatal("redirect response body was not closed")
	}

	err = Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: testVars(), Doer: doer, RejectRedirects: false,
	})
	var statusErr *StatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusFound {
		t.Fatalf("non-redirect-error mode err = %v, want status 302", err)
	}
}

type trackingBody struct {
	io.Reader
	closed *bool
}

func (b *trackingBody) Close() error {
	if b.closed != nil {
		*b.closed = true
	}
	return nil
}

func TestDoRejectsEmptyAndMalformedSuccessResponses(t *testing.T) {
	for _, body := range []string{"", "   \n\t"} {
		called := false
		err := Do(context.Background(), Request{
			Method: http.MethodGet, Path: "/v1/benefit-grants/", Out: &struct{}{},
			Vars: testVars(), Doer: stubDoer(func(*http.Request) (*http.Response, error) {
				called = true
				return response(200, body), nil
			}),
		})
		if !errors.Is(err, ErrEmptyResponse) {
			t.Fatalf("body %q: err = %v, want ErrEmptyResponse", body, err)
		}
		if !called {
			t.Fatal("expected request to be sent")
		}
	}
	for _, tc := range []struct {
		name string
		out  any
	}{
		{"struct destination", &struct{}{}},
		{"nil destination", nil},
	} {
		for _, body := range []string{"{", `{"id":`} {
			err := Do(context.Background(), Request{
				Method: http.MethodGet, Path: "/v1/orders/1", Out: tc.out,
				Vars: testVars(), Doer: stubDoer(func(*http.Request) (*http.Response, error) {
					return response(200, body), nil
				}),
			})
			if err == nil || errors.Is(err, ErrEmptyResponse) {
				t.Fatalf("%s body %q: err = %v, want JSON syntax error", tc.name, body, err)
			}
		}
	}
	for _, tc := range []struct {
		name string
		out  any
	}{
		{"struct destination", &struct{}{}},
		{"nil destination", nil},
	} {
		err := Do(context.Background(), Request{
			Method: http.MethodGet, Path: "/v1/orders/1", Out: tc.out,
			Vars: testVars(), Doer: stubDoer(func(*http.Request) (*http.Response, error) {
				return response(200, `{"id":"order-1"}`), nil
			}),
		})
		if err != nil {
			t.Fatalf("%s valid JSON err = %v", tc.name, err)
		}
	}
}

func TestDoPreservesStatusWithoutProviderBody(t *testing.T) {
	secret := `{"detail":"secret@example.invalid polar_c_secret"}`
	err := Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: testVars(), Doer: stubDoer(func(*http.Request) (*http.Response, error) {
			return response(503, secret), nil
		}),
	})
	var statusErr *StatusError
	if !errors.As(err, &statusErr) || statusErr.Status != 503 {
		t.Fatalf("err = %#v, want StatusError 503", err)
	}
	if err.Error() != "Polar API request failed with status 503" || strings.Contains(err.Error(), "secret") {
		t.Fatalf("status error = %q", err.Error())
	}
	if IsConnectionError(err) {
		t.Fatal("status error must not be collapsed to connection error")
	}
}

type errorBody struct {
	err error
}

func (b errorBody) Read([]byte) (int, error) { return 0, b.err }
func (b errorBody) Close() error             { return nil }

func TestDoBoundsAndWrapsTransportErrors(t *testing.T) {
	err := Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: testVars(), Doer: stubDoer(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: errorBody{err: httpx.ErrBodyTooLarge}}, nil
		}),
	})
	if !errors.Is(err, ErrTooLarge) || IsConnectionError(err) {
		t.Fatalf("body too large err = %v, want ErrTooLarge", err)
	}

	networkErr := errors.New("connection refused")
	err = Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: testVars(), Doer: stubDoer(func(*http.Request) (*http.Response, error) {
			return nil, networkErr
		}),
	})
	if !errors.Is(err, networkErr) || !IsConnectionError(err) {
		t.Fatalf("transport err = %v, want wrapped network error", err)
	}

	err = Do(context.Background(), Request{
		Method: http.MethodGet, Path: "/v1/orders/1", Out: &struct{}{},
		Vars: testVars(), Doer: stubDoer(func(*http.Request) (*http.Response, error) {
			return nil, nil
		}),
	})
	if !errors.Is(err, ErrNoResponse) || !IsConnectionError(err) {
		t.Fatalf("nil response err = %v, want ErrNoResponse", err)
	}
}

func TestDoRequestRoutingHeadersAndUTF8Body(t *testing.T) {
	var got *http.Request
	var body []byte
	err := Do(context.Background(), Request{
		Method: http.MethodPost, Path: "/v1/checkouts/",
		Body: map[string]any{
			"customer_name": "Ñandú 😀 créditos \u2028",
			"html_probe":    "a<b>",
		},
		Headers: map[string]string{"Idempotency-Key": "gift-purchase:abc"},
		Out:     &GiftCheckoutTest{},
		Vars: platform.MapVars{
			"POLARSH_OAT":          "dummy-token",
			"POLARSH_API_BASE_URL": "https://sandbox-api.polar.sh/",
			"POLARSH_ENVIRONMENT":  "production",
		},
		Doer: stubDoer(func(req *http.Request) (*http.Response, error) {
			got = req
			body, _ = io.ReadAll(req.Body)
			return response(201, `{"id":"co_1","metadata":{"name":"Ñandú 😀"}}`), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Scheme+"://"+got.URL.Host != "https://sandbox-api.polar.sh" || got.URL.Path != "/v1/checkouts/" {
		t.Fatalf("URL = %s", got.URL.String())
	}
	if got.Method != http.MethodPost || got.Header.Get("Authorization") != "Bearer dummy-token" ||
		got.Header.Get("Content-Type") != "application/json" ||
		got.Header.Get("Idempotency-Key") != "gift-purchase:abc" {
		t.Fatalf("method/headers = %s %+v", got.Method, got.Header)
	}
	if !utf8.Valid(body) || !strings.Contains(string(body), "Ñandú 😀 créditos") ||
		!strings.Contains(string(body), "a<b>") || !strings.Contains(string(body), "\u2028") {
		t.Fatalf("body did not preserve UTF-8 and unescaped HTML: %s", body)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
}

type GiftCheckoutTest struct {
	ID       string         `json:"id"`
	Metadata map[string]any `json:"metadata"`
}
