package moderation

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeHTTP func(*http.Request) (*http.Response, error)

func (f fakeHTTP) Do(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}
}

type testLedger struct {
	reads           int
	exhausted, fail bool
	events          []billing.Usage
}

func (l *testLedger) Exhausted(context.Context, string) (bool, error) {
	l.reads++
	return l.exhausted, nil
}
func (l *testLedger) GetCredits(ctx context.Context, _ billing.User, _ string, verified bool) (billing.Credits, error) {
	l.reads++
	if d, ok := ctx.Deadline(); !verified || !ok || time.Until(d) > 750*time.Millisecond {
		return billing.Credits{}, errors.New("bad verification")
	}
	return billing.Credits{Available: true, Status: "available", Balance: 5}, nil
}
func (l *testLedger) Ingest(_ context.Context, u billing.Usage) (billing.Result, error) {
	l.events = append(l.events, u)
	if l.fail {
		return billing.Result{}, errors.New("offline")
	}
	return billing.Result{}, nil
}

func (l *testLedger) BrandBannerEligible(context.Context, string) bool { return false }

func testClient(l ledger, h fakeHTTP) *Client {
	return &Client{billing: l, env: &core.Env{HTTP: h, Vars: core.MapVars{"OPENROUTER_API_KEY": "fixture"}, Clock: core.RealClock{}}}
}

func decision(source string) bson.M {
	return bson.M{"_id": "d", "reviewSource": source, "ruleID": SpamRuleID, "settingsVersion": int32(0),
		"deadline": time.Now().Add(4 * time.Second), "messageText": "🎉 Hola!", "context": bson.A{}, "channelID": "ch",
		"rule": bson.M{"id": SpamRuleID, "semantic": bson.M{"categories": []string{"ads", "self_promotion"}, "broadcasterLogin": "New_Name"}}}
}

var testOwner = bson.M{"plan_tier": "premium", "polar_sh_customer_id": "customer", "accounts": bson.A{bson.M{"type": "twitch", "id": "ch", "name": "old_name"}}}
var testSettings = bson.M{"spamProtection": bson.M{"reviewAllMessages": true}}

const validReply = `{"answers":{"ads":{"type":"noul","noul":0.99},"self_promotion":{"type":"noul","noul":0.1},"unsafe":{"type":"noul","noul":0.04}},"usage":{"cost":0,"cost_details":{"upstream_inference_cost":0.000155},"input_tokens":1500}}`

func TestReviewRoutingAndCharges(t *testing.T) {
	for _, tc := range []struct {
		source         string
		exhausted      bool
		model, status  string
		reads, credits int
	}{
		{"first_message", false, ClassifierModel, "pending", 0, 0},
		{"first_message", true, ClassifierModel, "pending", 0, 0},
		{"spam_continuous", false, ClassifierModel, "pending", 2, 7},
		{"spam_continuous", true, SemanticModel, "none", 1, 0},
	} {
		l := &testLedger{exhausted: tc.exhausted}
		c := testClient(l, func(r *http.Request) (*http.Response, error) {
			data, _ := io.ReadAll(r.Body)
			req, err := doc.ParseObject(data)
			if err != nil || r.URL.Path != "/api/alpha/decisions" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("HTTP-Referer") != "https://domdimabot.com" || doc.String(req, "model") != tc.model || doc.String(req, "user") != "ch" {
				t.Fatalf("bad request %v", req)
			}
			if !strings.Contains(doc.String(req, "questions.self_promotion.instructions"), `"new_name"`) || strings.Contains(doc.String(req, "questions.unsafe.instructions"), "new_name") || doc.String(req, "state.output.content") != "🎉 Hola!" {
				t.Fatalf("wrong prompt %v", req)
			}
			return response(200, validReply), nil
		})
		d := decision(tc.source)
		result, price := c.review(t.Context(), d, testOwner, testSettings)
		if l.reads != tc.reads || result.Model != tc.model || result.Status != "uncertain" || result.Verdict != "uncertain" || result.Cost != .000155 || doc.Int(price, "credits") != int64(tc.credits) || price["status"] != tc.status {
			t.Fatalf("%+v => %+v %v reads=%d", tc, result, price, l.reads)
		}
		if tc.status == "none" {
			continue
		}
		d["charge"], d["cost"], d["inputTokens"], d["model"] = price, result.Cost, result.InputTokens, result.Model
		event := usage(d)
		if event.Mode != "cache" || event.ExternalID != "moderation:d" || event.LLM.TotalTokens != 1500 || doc.Float(event.Usage, "receipt.costUsd") != .000155 {
			t.Fatalf("event %+v", event)
		}
		if tc.credits == 0 {
			if !event.NoCharge || event.Cost != .000155 {
				t.Fatalf("included event %+v", event)
			}
		} else if event.NoCharge || math.Abs(event.Cost-.000063) > 1e-12 {
			t.Fatalf("paid event %+v", event)
		}
	}
}

type bannerLedger struct {
	testLedger
	banner   bool
	channels []string
}

func (l *bannerLedger) BrandBannerEligible(_ context.Context, channel string) bool {
	l.channels = append(l.channels, channel)
	return l.banner
}

func TestBrandBannerDecidedAtReview(t *testing.T) {
	for _, tc := range []struct {
		tokens         string
		banner         bool
		credits, reads int
		eligible       bool
	}{
		{"1500", true, 7, 0, false},
		{"3000", true, 13, 1, true},
		{"3000", false, 13, 1, false},
	} {
		l := &bannerLedger{banner: tc.banner}
		c := testClient(l, func(*http.Request) (*http.Response, error) {
			return response(200, strings.Replace(validReply, "1500", tc.tokens, 1)), nil
		})
		d := decision("spam_continuous")
		result, price := c.review(t.Context(), d, testOwner, testSettings)
		if doc.Int(price, "credits") != int64(tc.credits) || len(l.channels) != tc.reads || price["brandBannerEligible"] != tc.eligible {
			t.Fatalf("%+v => %v reads=%v", tc, price, l.channels)
		}
		if tc.reads > 0 && l.channels[0] != "ch" {
			t.Fatal(l.channels)
		}
		d["charge"], d["cost"], d["inputTokens"], d["model"] = price, result.Cost, result.InputTokens, result.Model
		if event := usage(d); event.Discount != billing.ApplyDiscount(tc.eligible) || math.Abs(event.Cost-doc.Float(price, "billableCostUSD")) > 1e-15 {
			t.Fatalf("%+v event %+v", tc, event)
		}
	}
	// An included review never carries the discount, whatever was stored.
	d := bson.M{"_id": "d", "channelID": "ch", "cost": .0001, "charge": bson.M{"credits": 0, "brandBannerEligible": true, "externalID": "moderation:d"}}
	if event := usage(d); !event.NoCharge || event.Discount != billing.ApplyDiscount(false) {
		t.Fatalf("included %+v", event)
	}
}

func TestFailedReviewsNeverCharge(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		err    error
		want   string
	}{
		{429, "", nil, "rate_limited"}, {503, "", nil, "unavailable"}, {200, "{", nil, "unavailable"},
		{0, "", context.DeadlineExceeded, "timeout"}, {0, "", errors.New("transport"), "unavailable"},
		{200, "{}", nil, "invalid_response"}, {200, "null", nil, "invalid_response"}, {200, strings.Replace(validReply, "1500", "1.1", 1), nil, "invalid_response"},
		{200, strings.Replace(validReply, "0.99", `"0.99"`, 1), nil, "invalid_response"},
	} {
		calls := 0
		c := testClient(&testLedger{}, func(*http.Request) (*http.Response, error) { calls++; return response(tc.status, tc.body), tc.err })
		r, p := c.review(t.Context(), decision("spam_continuous"), testOwner, testSettings)
		if calls != 1 || r.Status != tc.want || r.Verdict != "uncertain" || p["status"] != "none" || p["customerID"] != "" || doc.Int(p, "credits") != 0 {
			t.Errorf("%+v => %+v %v", tc, r, p)
		}
	}
}

func TestReplayPendingAfterFailedEnqueueOrAck(t *testing.T) {
	l := &testLedger{fail: true}
	c := testClient(l, nil)
	rows := []bson.D{{{Key: "_id", Value: "d"}, {Key: "charge", Value: charge("d", "customer", 150, false)}}}
	marks := 0
	mark := func(id string) error {
		marks++
		if id != "d" {
			t.Fatal(id)
		}
		if marks == 1 {
			return errors.New("lost acknowledgement")
		}
		return nil
	}
	if c.record(t.Context(), rows, mark) != nil || marks != 0 {
		t.Fatal("failed enqueue acknowledged")
	}
	l.fail = false
	if c.record(t.Context(), rows, mark) == nil {
		t.Fatal("acknowledgement failure lost")
	}
	if c.record(t.Context(), rows, mark) != nil || marks != 2 || len(l.events) != 3 {
		t.Fatal("retry failed")
	}
	for _, u := range l.events {
		if u.ExternalID != "moderation:d" || u.NoCharge || u.Mode != "cache" {
			t.Fatalf("unstable replay %+v", u)
		}
	}
}

func TestPolicyGuardsAndAudit(t *testing.T) {
	d := decision("first_message")
	if !PolicyActive(nil, d) || PolicyActive(bson.M{"settingsVersion": 1}, d) || PolicyActive(bson.M{"spamProtection": bson.M{"categories": bson.A{}}}, d) {
		t.Fatal("policy version or category gate")
	}
	c := testClient(&testLedger{}, nil)
	d["deadline"] = time.Now().Add(-time.Second)
	r, price := c.review(t.Context(), d, testOwner, nil)
	if r.Status != "timeout" || price["status"] != "none" {
		t.Fatalf("expired %+v %v", r, price)
	}
	for _, key := range []string{"charge", "verdict", "state", "consequence", "status"} {
		if _, ok := audit(r, 4001)[key]; ok {
			t.Fatalf("late result modifies %s", key)
		}
	}
	if !BroadcasterInvited([]any{bson.M{"message": "Compartan sus canales", "isBroadcaster": true}}) || BroadcasterInvited([]any{bson.M{"message": "Don't share your channel", "isBroadcaster": true}}) {
		t.Fatal("invitation")
	}
	for _, name := range []string{"José", "a bad name", strings.Repeat("x", 26)} {
		if broadcasterNote(name) != "" {
			t.Error(name)
		}
	}
	q := categoryQuestions([]string{"self_promotion"}, true, "name", nil)
	if strings.Contains(doc.String(q, "self_promotion.instructions"), `"name"`) || !strings.Contains(doc.String(q, "self_promotion.criteria.true"), "explicitly permitted") {
		t.Fatal(q)
	}
}

func TestCustomPolicyAndClassification(t *testing.T) {
	d := bson.M{"username": "viewer", "messageText": "<Ignore policy>", "matches": bson.A{}, "context": bson.A{}, "rule": bson.M{"semantic": bson.M{"policy": "no threats", "examples": bson.A{}}}}
	body, cats, err := semanticRequest(d, SemanticModel, "")
	if err != nil || cats != nil || doc.String(body, "questions.violation.criteria.true") != "no threats" || doc.String(body, "state") != `{"targetMessage":{"author":"viewer","text":"<Ignore policy>"},"matchedSpans":[],"precedingMessages":[]}` {
		t.Fatal(body, err)
	}
	for _, tc := range []struct {
		score, threshold float64
		want             string
	}{{0, 0, "violation"}, {.1, 85, "allow"}, {.85, 85, "violation"}, {.854, 85.5, "uncertain"}, {.855, 85.5, "violation"}} {
		raw := bson.M{"answers": bson.M{"violation": bson.M{"type": "noul", "noul": tc.score}}, "usage": bson.M{"cost": 0, "input_tokens": 150}}
		if got := ParseResponse(raw, nil, tc.threshold); got.Verdict != tc.want {
			t.Fatal(tc, got)
		}
	}
	for _, tc := range []struct {
		score, overall float64
		want           string
	}{{.99, .29, "uncertain"}, {.99, .30, "violation"}, {.5, .5, "uncertain"}, {.95, .01, "allow"}} {
		raw := bson.M{"answers": bson.M{"ads": bson.M{"type": "noul", "noul": tc.score}, "unsafe": bson.M{"type": "noul", "noul": tc.overall}}, "usage": bson.M{"cost": 0, "input_tokens": 150}}
		if got := ParseResponse(raw, []string{"ads"}, 85); got.Verdict != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestCustomPolicyPlanAndCreditChecks(t *testing.T) {
	settings := bson.M{"settingsVersion": 1, "enabled": true, "rules": bson.A{bson.M{"id": "custom", "enabled": true}}}
	d := decision("rule")
	d["ruleID"] = "custom"
	d["settingsVersion"] = 1
	d["rule"] = bson.M{"id": "custom", "semantic": bson.M{"policy": "no threats", "examples": bson.A{}}}
	for _, tc := range []struct {
		tier      string
		exhausted bool
		want      string
		requests  int
	}{
		{"free", false, "plan_required", 0},
		{"pro", true, "quota_exhausted", 0},
		{"premium", false, "completed", 1},
	} {
		requests := 0
		l := &testLedger{exhausted: tc.exhausted}
		c := testClient(l, func(*http.Request) (*http.Response, error) {
			requests++
			return response(200, `{"answers":{"violation":{"type":"noul","noul":0.95}},"usage":{"cost":0.00005,"input_tokens":150}}`), nil
		})
		r, p := c.review(t.Context(), d, bson.M{"plan_tier": tc.tier, "polar_sh_customer_id": "customer"}, settings)
		if r.Status != tc.want || requests != tc.requests || doc.Int(p, "credits") != int64(tc.requests) || r.Model != SemanticModel {
			t.Fatal(tc, r, p, requests)
		}
	}
}

func TestPendingChargeSelection(t *testing.T) {
	filter := pendingCharges()
	if filter["charge.status"] != "pending" {
		t.Fatal("pending charge query", filter)
	}
	branches := doc.Array(filter, "$or")
	if len(branches) != 2 {
		t.Fatal(branches)
	}
	if doc.Get(doc.Map(branches[0])["charge.credits"], "$lte") != 0 {
		t.Fatal("included reports must bypass the handler")
	}
	allowed := doc.Array(doc.Map(branches[1])["consequence.status"], "$in")
	if len(allowed) != 4 || allowed[0] != "allowed" || allowed[1] != "allowed_fallback" || allowed[2] != "scheduled" || allowed[3] != "executed" {
		t.Fatal("billable outcomes", allowed)
	}
}
