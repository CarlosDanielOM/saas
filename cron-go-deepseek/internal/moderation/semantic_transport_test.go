package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type moderationTestClock struct {
	now time.Time
}

func (c *moderationTestClock) Now() time.Time { return c.now }

func (c *moderationTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}

func (c *moderationTestClock) Sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

func responseWith(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func sampleDecision(now time.Time, message string) *ModerationDecision {
	return &ModerationDecision{
		ID:          "dec-1",
		ChannelID:   "ch-1",
		Username:    "用户",
		UserLogin:   "viewer_login",
		MessageText: message,
		Rule: ModerationRule{
			ID: "custom",
			Semantic: &SemanticPolicy{
				Enabled:          true,
				ThresholdPercent: FloatPtr(85),
				Policy:           "Prohibit negative behavior.",
				Examples:         []SemanticExample{},
			},
		},
		Matches:  []ModerationMatch{{MatcherID: "m", Text: "Café", Start: 0, End: 5}},
		Context:  []ModerationContextMessage{},
		Deadline: now.Add(4 * time.Second),
	}
}

func TestEvaluateSemanticDecisionTransportAndMultibyte(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := &moderationTestClock{now: now}
	decision := sampleDecision(now, "Café 🎉 世界")
	called := false
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		if req.Method != http.MethodPost || req.URL.String() != "https://openrouter.ai/api/alpha/decisions" {
			t.Fatalf("request = %s %s", req.Method, req.URL.String())
		}
		if req.Header.Get("Authorization") != "Bearer test-key" || req.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("headers = %+v", req.Header)
		}
		if req.Header.Get("HTTP-Referer") != "https://domdimabot.com" ||
			req.Header.Get("X-OpenRouter-Title") != "DomDimaBot" ||
			req.Header.Get("X-OpenRouter-Description") != "DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun." ||
			req.Header.Get("X-OpenRouter-Categories") != "general-chat, roleplay" {
			t.Fatalf("attribution headers = %+v", req.Header)
		}
		if _, hasDeadline := req.Context().Deadline(); !hasDeadline {
			t.Fatal("provider request missing deadline")
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if !strings.Contains(string(raw), "Café 🎉 世界") {
			t.Fatalf("multibyte message not preserved in body: %s", raw)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if payload["model"] != SemanticModel || payload["user"] != "ch-1" {
			t.Fatalf("payload = %#v", payload)
		}
		stateText, ok := payload["state"].(string)
		if !ok {
			t.Fatalf("state type = %T", payload["state"])
		}
		var state map[string]any
		if err := json.Unmarshal([]byte(stateText), &state); err != nil {
			t.Fatalf("decode state: %v", err)
		}
		target := state["targetMessage"].(map[string]any)
		if target["author"] != "用户" || target["text"] != "Café 🎉 世界" {
			t.Fatalf("state target = %#v", target)
		}
		return responseWith(200, `{"model":"respan/span-01-lite","provider":"Respan","id":"fixture-generation","answers":{"violation":{"type":"noul","noul":0.99}},"usage":{"cost":0.0000063,"input_tokens":150}}`), nil
	})
	result := EvaluateSemanticDecision(context.Background(), doer, "test-key", decision, SemanticModel, "", clock)
	if !called {
		t.Fatal("provider not called")
	}
	if result.Verdict != "violation" || result.Status != "completed" || result.Model != "respan/span-01-lite" ||
		result.Provider != "Respan" || result.ProviderRequestID != "fixture-generation" ||
		result.InputTokens != 150 || result.Cost != 0.0000063 || result.Scores["violation"] != 0.99 {
		t.Fatalf("result = %+v", result)
	}
	if violation, ok := result.Scores["violation"].(float64); !ok || violation != 0.99 {
		t.Fatalf("score = %#v", result.Scores)
	}
}

func TestEvaluateSemanticDecisionFailOpenStatuses(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := &moderationTestClock{now: now}
	decision := sampleDecision(now, "hello")

	cases := []struct {
		name   string
		doer   platform.Doer
		key    string
		status string
	}{
		{
			name:   "rate limited",
			doer:   platform.DoerFunc(func(*http.Request) (*http.Response, error) { return responseWith(429, `{}`), nil }),
			key:    "key",
			status: "rate_limited",
		},
		{
			name:   "unavailable status",
			doer:   platform.DoerFunc(func(*http.Request) (*http.Response, error) { return responseWith(503, `{}`), nil }),
			key:    "key",
			status: "unavailable",
		},
		{
			name: "invalid response",
			doer: platform.DoerFunc(func(*http.Request) (*http.Response, error) {
				return responseWith(200, `{"answers":{"violation":{"type":"noul","noul":"yes"}}}`), nil
			}),
			key:    "key",
			status: "invalid_response",
		},
		{
			name:   "network error",
			doer:   platform.DoerFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") }),
			key:    "key",
			status: "unavailable",
		},
		{
			name: "missing key",
			doer: platform.DoerFunc(func(*http.Request) (*http.Response, error) {
				t.Fatal("must not call provider without key")
				return nil, nil
			}),
			key:    "",
			status: "unavailable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := EvaluateSemanticDecision(context.Background(), tc.doer, tc.key, decision, SemanticModel, "", clock)
			if result.Status != tc.status || result.Verdict != "uncertain" || result.Model != SemanticModel {
				t.Fatalf("result = %+v, want status %s", result, tc.status)
			}
		})
	}
	contextDecision := sampleDecision(now, "hello")
	contextDecision.ChannelID = "   "
	if got := EvaluateSemanticDecision(context.Background(), platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("must not call provider for invalid context")
		return nil, nil
	}), "key", contextDecision, SemanticModel, "", clock); got.Status != "invalid_context" {
		t.Fatalf("invalid context = %+v", got)
	}
	expired := sampleDecision(now, "hello")
	expired.Deadline = now.Add(-time.Second)
	if got := EvaluateSemanticDecision(context.Background(), platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("must not call provider for expired deadline")
		return nil, nil
	}), "key", expired, SemanticModel, "", clock); got.Status != "timeout" {
		t.Fatalf("expired = %+v", got)
	}
	timeoutDoer := platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	})
	if got := EvaluateSemanticDecision(context.Background(), timeoutDoer, "key", decision, SemanticModel, "", clock); got.Status != "timeout" {
		t.Fatalf("deadline error = %+v", got)
	}
	spamRule := SpamRuleForContext(nil, nil, "")
	spamDecision := &ModerationDecision{ChannelID: "ch-1", MessageText: "hello", Rule: spamRule, Deadline: now.Add(4 * time.Second), Context: []ModerationContextMessage{}}
	spamResult := EvaluateSemanticDecision(context.Background(), platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer key" {
			t.Fatal("missing authorization")
		}
		return responseWith(200, `{"model":"openai/gpt-6-luna-decisions","id":"luna-1","answers":{"spam":{"type":"noul","noul":0.01},"ads":{"type":"noul","noul":0.01},"self_promotion":{"type":"noul","noul":0.01},"unsafe":{"type":"noul","noul":0.01}},"usage":{"cost":0.0000063,"input_tokens":150}}`), nil
	}), "key", spamDecision, SpamClassifierModel, "stored_name", clock)
	if spamResult.Verdict != "allow" || spamResult.Status != "completed" || spamResult.Model != "openai/gpt-6-luna-decisions" {
		t.Fatalf("spam result = %+v", spamResult)
	}
}

func TestGenerateMuseVariationsTransport(t *testing.T) {
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != "https://openrouter.ai/api/v1/chat/completions" {
			t.Fatalf("request = %s %s", req.Method, req.URL.String())
		}
		if req.Header.Get("Authorization") != "Bearer key" || req.Header.Get("X-OpenRouter-Title") != "DomDimaBot" {
			t.Fatalf("headers = %+v", req.Header)
		}
		var payload map[string]any
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if payload["model"] != VariationModel || payload["user"] != "ch-1" {
			t.Fatalf("payload = %#v", payload)
		}
		messages := payload["messages"].([]any)
		userMessage := messages[1].(map[string]any)
		var userPayload map[string]any
		if err := json.Unmarshal([]byte(userMessage["content"].(string)), &userPayload); err != nil {
			t.Fatalf("decode user content: %v", err)
		}
		terms := userPayload["terms"].([]any)
		if len(terms) != 2 || terms[0] != "fuck" || terms[1] != "rinn" {
			t.Fatalf("terms = %#v", terms)
		}
		if payload["response_format"].(map[string]any)["type"] != "json_schema" {
			t.Fatalf("response_format = %#v", payload["response_format"])
		}
		content := `{"entries":[{"term":"fuck","spellings":["fcky","facky","fucky","fucking"]},{"term":"rinn","spellings":["rin","rinin"]}]}`
		response, _ := json.Marshal(map[string]any{
			"model":   VariationModel,
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": content}}},
			"usage":   map[string]any{"prompt_tokens": 200, "completion_tokens": 100, "cost": 0.00004},
		})
		return responseWith(200, string(response)), nil
	})
	result, err := GenerateMuseVariations(context.Background(), doer, "key", []string{"fuck", "rinn"}, "ch-1")
	if err != nil {
		t.Fatalf("GenerateMuseVariations error: %v", err)
	}
	if result.Model != VariationModel || len(result.Entries) != 2 {
		t.Fatalf("result = %+v", result)
	}
	if cost, ok := result.Usage["cost"].(float64); !ok || cost != 0.00004 {
		t.Fatalf("usage = %#v", result.Usage)
	}
	for _, text := range []string{"fcky", "facky", "fucky", "fucking"} {
		if len(FindBlacklistMatches(text, nil, []ModerationPattern{result.Entries[0].Pattern})) == 0 {
			t.Fatalf("generated variant did not match %q", text)
		}
	}
	if len(FindBlacklistMatches("bring", nil, []ModerationPattern{result.Entries[1].Pattern})) != 0 {
		t.Fatal("generated variation crossed word boundary")
	}
	if _, err := GenerateMuseVariations(context.Background(), doer, "key", []string{"fuck"}, "   "); err == nil || err.Error() != "channel_context_required" {
		t.Fatalf("empty channel = %v", err)
	}
	if got, err := GenerateMuseVariations(context.Background(), doer, "", []string{"fuck"}, "ch-1"); err == nil || err.Error() != "generation_unavailable" {
		t.Fatalf("missing key = %+v %v", got, err)
	}
}

func TestGenerateMuseVariationsProviderErrors(t *testing.T) {
	base := func(body string, status int) platform.Doer {
		return platform.DoerFunc(func(*http.Request) (*http.Response, error) {
			return responseWith(status, body), nil
		})
	}
	if _, err := GenerateMuseVariations(context.Background(), base(`{}`, 503), "key", []string{"fuck"}, "ch"); err == nil || err.Error() != "generation_unavailable" {
		t.Fatalf("503 error = %v", err)
	}
	if _, err := GenerateMuseVariations(context.Background(), base(`{"choices":[{"finish_reason":"length","message":{"content":"{}"}}]}`, 200), "key", []string{"fuck"}, "ch"); err == nil || err.Error() != "invalid_generation" {
		t.Fatalf("finish_reason error = %v", err)
	}
	if _, err := GenerateMuseVariations(context.Background(), base(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"entries\":[]}"}}]}`, 200), "key", []string{"fuck"}, "ch"); err == nil || err.Error() != "invalid_generation" {
		t.Fatalf("missing entry error = %v", err)
	}
	if _, err := GenerateMuseVariations(context.Background(), base(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"entries\":[{\"term\":\"fuck\",\"spellings\":[\".*\"]}]}"}}]}`, 200), "key", []string{"fuck"}, "ch"); err == nil || strings.Contains(err.Error(), "generation_unavailable") {
		t.Fatalf("invalid spelling error = %v", err)
	}
	for _, content := range []string{
		`{"entries":[{"term":"fuck"}]}`,
		`{"entries":[{"term":"fuck","spellings":null}]}`,
		`{"entries":[{"term":"fuck","spellings":"fck"}]}`,
		`{"entries":[{"term":"fuck","spellings":42}]}`,
		`{"entries":[{"term":"fuck","spellings":{"0":"fck"}}]}`,
	} {
		body, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": content}}},
		})
		if _, err := GenerateMuseVariations(context.Background(), base(string(body), 200), "key", []string{"fuck"}, "ch"); err == nil {
			t.Fatalf("invalid provider spellings accepted: %s", content)
		}
	}
	emptySpellings, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": `{"entries":[{"term":"fuck","spellings":[]}]}`}}},
	})
	if result, err := GenerateMuseVariations(context.Background(), base(string(emptySpellings), 200), "key", []string{"fuck"}, "ch"); err != nil || len(result.Entries) != 1 {
		t.Fatalf("empty provider spellings rejected: %+v %v", result, err)
	}
	if _, err := GenerateMuseVariations(context.Background(), platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network down")
	}), "key", []string{"fuck"}, "ch"); err == nil {
		t.Fatal("network error should fail")
	}
}
