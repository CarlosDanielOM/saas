package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func offlineClient(f roundTrip) *Client {
	return New(&core.Env{Clock: core.RealClock{}, Vars: core.MapVars{"POLARSH_OAT": "fixture", "POLARSH_API_BASE_URL": "https://polar.invalid/"}, HTTP: &http.Client{Transport: f}})
}
func response(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestUsageUnits(t *testing.T) {
	fixed, characters, zero := 48.0, 32, 0.0
	llm := &LLM{Model: "openai/test:model", PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
	for _, tc := range []struct {
		name         string
		u            Usage
		usd, credits float64
		cents        any
	}{
		{"price in cents", Usage{Cost: 0.123}, 0.00123, 123, nil},
		{"activation", Usage{Cost: -25, Reason: "Free benefits"}, -0.25, -25000, nil},
		{"tokens", Usage{Cost: 0.001234, LLM: llm}, 0.001234, 124, 0.1234},
		{"precision", Usage{Cost: 0.000000123456, LLM: llm}, 0.000000123456, 1, 0.0000123456},
		{"tiny", Usage{Cost: 4e-11, LLM: llm}, 4e-11, 0, 4e-9},
		{"sponsored", Usage{Cost: 0.001234, LLM: llm, NoCharge: true}, 0.001234, 0, 0.1234},
		{"voice", Usage{Cost: 0.0004123456789, Credits: &fixed, Characters: &characters}, 0.0004123456789, 48, 0.04123457},
		{"token plan voice", Usage{Cost: 0.00192, ProviderCost: &zero, Credits: &fixed, Characters: &characters}, 0.00192, 48, 0.0},
		{"self hosted", Usage{Credits: &fixed}, 0, 48, 0.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := tc.u
			u.CustomerID = "c"
			e, err := u.event()
			if err != nil {
				t.Fatal(err)
			}
			m := e.Metadata
			if m["credits"] != tc.credits || m["cost"] != tc.usd || object(m["_cost"])["amount"] != tc.cents {
				t.Fatalf("accounting: %#v", m)
			}
			if tc.cents == nil && m["_cost"] != nil {
				t.Fatal("price exposed as provider cost")
			}
			if u.LLM != nil {
				wire := object(object(wireEvent(e)["metadata"])["_llm"])
				if wire["input_tokens"] != 10 || wire["model"] != "test" || object(m["_llm"])["inputTokens"] != 10 {
					t.Fatal(wire)
				}
			}
		})
	}
}

func TestPrivateReceiptAndUnicode(t *testing.T) {
	details := map[string]any{"source": "redemption", "voice": "🌈", "model": "voice", "costUsd": 0, "actor": map[string]any{
		"id": "not-id", "login": "  USER_1 ", "name": "\u0000 " + strings.Repeat("🐦", 65),
	}}
	u := Usage{CustomerID: "c", ChannelID: "42", ExternalID: "語", Reason: "tts_fish", Usage: map[string]any{"source": "ast", "receipt": details}}
	e, err := u.event()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(wireEvent(e))
	if strings.Contains(string(raw), "🐦") || strings.Contains(string(raw), "redemption") || e.Metadata["usage_source"] != "ast" {
		t.Fatal(string(raw))
	}
	r := buildReceipt(e, "42", details, time.UnixMilli(123))
	if r["actorId"] != nil || r["actorName"] != strings.Repeat("🐦", 64) || r["actorLogin"] != "user_1" || r["source"] != "redemption" || r["voice"] != "🌈" || r["costUsd"] != 0.0 || r["id"] != "語" || r["occurredAt"] != "1970-01-01T00:00:00.123Z" {
		t.Fatal(r)
	}
	if ProviderReportedCostUSD(nil) != nil || ProviderReportedCostUSD(map[string]any{"cost": -1}) != nil {
		t.Fatal("reported a missing cost")
	}
	cost := ProviderReportedCostUSD(map[string]any{"cost": 7, "cost_details": map[string]any{"upstream_inference_prompt_cost": 0.001, "upstream_inference_completions_cost": 0.002}})
	if cost == nil || *cost != 0.003 {
		t.Fatal("split cost")
	}
	if receiptCost(map[string]any{"_llm": true, "cost": 1}, map[string]any{"costUsd": nil}) != nil {
		t.Fatal("explicit unknown")
	}
}

func TestRedirectAndNamedGuard(t *testing.T) {
	calls := 0
	c := offlineClient(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls > 1 || req.URL.Host != "polar.invalid" || req.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal(req.URL)
		}
		res, _ := response(307, "redirect")
		res.Header.Set("Location", "https://other.invalid/")
		return res, nil
	})
	var e *HTTPError
	if err := c.Get(t.Context(), "/v1/events/", nil); !errors.As(err, &e) || e.Status != 307 {
		t.Fatal(err)
	}
	for _, path := range []string{"//other.invalid", "https://other.invalid", "/v1/events/#fragment"} {
		if c.Get(t.Context(), path, nil) == nil {
			t.Fatal(path)
		}
	}
	for _, event := range []Event{{Name: "ai_usage", ExternalID: "1", CustomerID: "c"}, {Name: "other", ExternalID: "1", CustomerID: "c", Metadata: map[string]any{"credits": 0}}} {
		if _, err := c.SendNamed(t.Context(), []Event{event}); err == nil {
			t.Fatal("accepted metered event")
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestSendNamedOptionalMetadata(t *testing.T) {
	c := offlineClient(func(req *http.Request) (*http.Response, error) {
		var payload struct{ Events []map[string]any }
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || len(payload.Events) != 2 {
			t.Fatal(payload, err)
		}
		if _, present := payload.Events[0]["metadata"]; present || object(payload.Events[1]["metadata"]) == nil {
			t.Fatal("omit nil metadata and preserve an explicit empty object", payload)
		}
		return response(200, `{"inserted":2}`)
	})
	counts, err := c.SendNamed(t.Context(), []Event{
		{Name: "ai_assistant", CustomerID: "c", ExternalID: "first"},
		{Name: "ai_assistant", CustomerID: "c", ExternalID: "second", Metadata: map[string]any{}},
	})
	if err != nil || counts.Inserted != 2 {
		t.Fatal(counts, err)
	}
}

func TestPolarTransportErrorIsSanitized(t *testing.T) {
	c := offlineClient(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private transport details")
	})
	if err := c.Get(t.Context(), "/v1/customers/private/state", nil); err == nil || err.Error() != "Polar request failed" {
		t.Fatal(err)
	}
}

func TestRetentionUsesBothIdentitiesAndFailsClosed(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	c := offlineClient(func(req *http.Request) (*http.Response, error) {
		calls++
		q := req.URL.Query()
		if q.Get("limit") != "100" {
			t.Fatal(q)
		}
		switch calls {
		case 1:
			if q.Get("external_customer_id") != "u" {
				t.Fatal(q)
			}
			return response(200, fmt.Sprintf(`{"items":[{"id":"s","status":"active","product_id":"%s"}],"pagination":{"max_page":2}}`, ProProductID))
		case 2:
			if q.Get("page") != "2" {
				t.Fatal(q)
			}
			return response(200, `{"items":[],"pagination":{"max_page":2}}`)
		case 3:
			if q.Get("customer_id") != "c" {
				t.Fatal(q)
			}
			return response(200, fmt.Sprintf(`{"items":[{"id":"s","status":"canceled","current_period_end":"2026-01-02T00:00:00Z","product_id":"%s"}],"pagination":{"max_page":1}}`, PremiumProductID))
		default:
			return response(200, `{"items":[]}`)
		}
	})
	user := User{ExternalID: "u", CustomerID: "c", PlanTier: Pro, PlanEventKey: "old"}
	tier, err := c.ChatRetentionPlanTier(t.Context(), user, now)
	if err != nil || tier != Premium || calls != 3 {
		t.Fatal(tier, calls, err)
	}
	if tier, err = c.ChatRetentionPlanTier(t.Context(), user, now); err == nil || tier != "" {
		t.Fatal("malformed page chose a tier")
	}
	if tier, err = c.ChatRetentionPlanTier(t.Context(), User{PlanTier: Pro}, now); err != nil || tier != Pro {
		t.Fatal("manual grant")
	}
}

func TestCreditMathAndCachedVersion(t *testing.T) {
	at := time.UnixMilli(123)
	m := map[string]any{"credited_units": "10000", "consumed_units": 40000, "balance": -30000}
	s := BuildCredits(m, Free, at)
	if s.Limit != 35000 || s.Balance != -5000 || !s.HasCreditPack || s.Status != "exhausted" {
		t.Fatal(s)
	}
	m["includesPlanCredits"] = IncludesPlanCredits([]map[string]any{{"productId": FreeProductID}})
	m["credited_units"] = 25000
	m["balance"] = -15000
	if s = BuildCredits(m, Free, at); s.Limit != 25000 || s.Balance != -15000 || s.HasCreditPack {
		t.Fatal(s)
	}
	if !IncludesPlanCredits(nil) || IncludesPlanCredits([]map[string]any{}) {
		t.Fatal("missing versus empty subscriptions")
	}
	c := New(&core.Env{Clock: core.RealClock{}})
	raw, _ := json.Marshal(snapshot{Credits: s, PlanVersion: PlanCacheVersion(at, "update")})
	parsed, ok := c.parseSnapshot(string(raw), true)
	if !ok || parsed.Credits != s || parsed.PlanVersion != "0000000000123:update" {
		t.Fatalf("snapshot %#v, %s", parsed, raw)
	}
	for _, raw := range []string{`{"version":2,"used":0,"limit":20}`, `{"version":3,"limit":1}`, `{"version":3,"limit":"200","used":0}`} {
		if _, ok := c.parseSnapshot(raw, true); ok {
			t.Fatal(raw)
		}
	}
	for _, credits := range []float64{math.NaN(), 0, 0.9, -1} {
		if err := c.GrantCredits(context.Background(), Grant{CustomerID: "c", Credits: credits}); err == nil {
			t.Fatal("invalid grant")
		}
	}
}
