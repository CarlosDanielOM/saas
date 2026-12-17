package defense

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func actionTestFloatPtr(value float64) *float64 { return &value }

func TestDefenseActionIDMatchesJSONStringifyBytes(t *testing.T) {
	if got, want := DefenseActionID("a", "b"), "e52ae02b0b70a5105df46ec9d52ff9ab6a056e3fbe86e1b3ced1c1192133e7c1"; got != want {
		t.Fatalf("DefenseActionID(a,b) = %s, want %s", got, want)
	}
	parts := []string{"café🎉", "世界\n", "ban"}
	manual := `["café🎉","世界\n","ban"]`
	sum := sha256.Sum256([]byte(manual))
	if got, want := DefenseActionID(parts[0], parts[1]), hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("multibyte id = %s, want %s", got, want)
	}
	if DefenseActionID("café🎉", "世界\n", "announcement") == DefenseActionID("café🎉", "世界\n") {
		t.Fatal("kind must participate in the action identity")
	}
	controlInput := `["a"` + "\v" + `b","c","ban"]`
	controlSum := sha256.Sum256([]byte(`["a\u000bb","c","ban"]`))
	if got, want := DefenseActionID("a\vb", "c"), hex.EncodeToString(controlSum[:]); got != want {
		t.Fatalf("control escape id = %s, want %s (input %q)", got, want, controlInput)
	}
}

func TestActionInsertFieldsDefaultsAndMultibyte(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	record := actionEnqueueRecord{
		ID:        DefenseActionID("chan-é", "evt-🚀", ActionKindAnnouncement),
		ChannelID: "chan-é", EventID: "evt-🚀", Kind: ActionKindAnnouncement,
		Message: "⚠️ ¡Avalancha de follows detectada!", Mode: "protection",
		AuthorizedAt: now, FollowedAt: nil, DelayMs: 2000,
	}
	expires := now.Add(time.Duration(ActionHorizonMs) * time.Millisecond)
	fields := actionInsertFields(record, expires, now)
	if fields["followedAt"] != nil {
		t.Fatalf("absent followedAt should stay omitted: %+v", fields)
	}
	locked, lockedTime := fields["lockedUntil"].(time.Time)
	if !lockedTime || !locked.Equal(ActionEpoch()) || fields["completedAt"] != nil ||
		fields["auditPending"] != false || fields["attempts"] != int64(0) {
		t.Fatalf("defaults = %+v", fields)
	}
	if fields["status"] != ActionStatusPending || fields["authorization"] != ActionAuthorizationAutomatic ||
		fields["message"] != record.Message || fields["mode"] != "protection" {
		t.Fatalf("defaults = %+v", fields)
	}
	if !fields["nextAttemptAt"].(time.Time).Equal(now.Add(2 * time.Second)) {
		t.Fatalf("nextAttemptAt = %v", fields["nextAttemptAt"])
	}
	if !fields["expiresAt"].(time.Time).Equal(expires) || !fields["createdAt"].(time.Time).Equal(now) {
		t.Fatalf("expires/created = %v %v", fields["expiresAt"], fields["createdAt"])
	}
	followed := now.Add(-time.Minute)
	record.FollowedAt = &followed
	fields = actionInsertFields(record, expires, now)
	if value, ok := fields["followedAt"].(time.Time); !ok || !value.Equal(followed) {
		t.Fatalf("followedAt = %v", fields["followedAt"])
	}
}

func TestActionOutcomePacingParity(t *testing.T) {
	result := ActionDefenseOutcome(ActionBanResponse{
		Error: true, Status: 429, Message: "Rate limited",
		RateLimitResetAt: actionTestFloatPtr(100000), RetryAfterMs: actionTestFloatPtr(150000),
	}, 7, 1000)
	if result.Status != "pending" || result.Failures != 7 || result.GlobalPause != 152000 || result.RetryAt < result.GlobalPause {
		t.Fatalf("429 outcome = %+v", result)
	}
	if got := ActionDefenseOutcome(ActionBanResponse{Error: false, Message: "Success"}, 0, 0); got.Status != "succeeded" {
		t.Fatalf("success outcome = %+v", got)
	}
	already := "The user specified in the user_id field is already banned."
	if got := ActionDefenseOutcome(ActionBanResponse{Error: true, Status: 400, Message: already}, 0, 0); got.Status != "succeeded" {
		t.Fatalf("already-banned outcome = %+v", got)
	}
	if got := ActionDefenseOutcome(ActionBanResponse{Error: true, Status: 400, Message: "user is already banned"}, 0, 0); got.Status != "succeeded" {
		t.Fatalf("already-banned short outcome = %+v", got)
	}
	if got := ActionDefenseOutcome(ActionBanResponse{Error: true, Status: 400, Message: "Unable to tell if already banned"}, 0, 0); got.Status != "failed" {
		t.Fatalf("other 400 outcome = %+v", got)
	}

	healthy := ActionBanResponse{Error: false, Message: "OK", RateLimitRemaining: actionTestFloatPtr(800), RateLimitResetAt: actionTestFloatPtr(60000)}
	pacing := ActionPacingResult{}
	for i := 0; i < 250; i++ {
		state := ActionPacingState{RatePerSecond: pacing.RatePerSecond, SuccessStreak: pacing.SuccessStreak}
		pacing = ActionAdaptivePacing(state, healthy, 0, "global")
		if i == 0 && (pacing.RatePerSecond != 5 || pacing.IntervalMs != 200) {
			t.Fatalf("initial pacing = %+v", pacing)
		}
	}
	if pacing.RatePerSecond != 10 || pacing.IntervalMs != 100 {
		t.Fatalf("ramped pacing = %+v", pacing)
	}
	if ActionHorizonMs != 3_600_000 {
		t.Fatalf("horizon = %d", ActionHorizonMs)
	}

	budget := ActionAdaptivePacing(ActionPacingState{RatePerSecond: 10}, ActionBanResponse{
		Error: false, Message: "OK", RateLimitRemaining: actionTestFloatPtr(40), RateLimitResetAt: actionTestFloatPtr(60000),
	}, 0, "global")
	if budget.IntervalMs != 3000 {
		t.Fatalf("budget interval = %+v", budget)
	}
	if got := ActionAdaptivePacing(ActionPacingState{RatePerSecond: 10}, ActionBanResponse{Error: false, Message: "OK"}, 0, "global"); got.RatePerSecond != 5 {
		t.Fatalf("absent headers pacing = %+v", got)
	}
	if got := ActionAdaptivePacing(ActionPacingState{RatePerSecond: 2}, ActionBanResponse{Error: false, Message: "OK"}, 0, "global"); got.RatePerSecond != 2 {
		t.Fatalf("low rate preserved pacing = %+v", got)
	}

	limited := ActionBanResponse{Error: true, Status: 429, Message: "Too many bans", RateLimitRemaining: actionTestFloatPtr(700), RateLimitResetAt: actionTestFloatPtr(60000)}
	if got := ActionAdaptivePacing(ActionPacingState{RatePerSecond: 10}, limited, 0, "channel"); got.RatePerSecond != 5 {
		t.Fatalf("endpoint pacing = %+v", got)
	}
	if got := ActionAdaptivePacing(ActionPacingState{RatePerSecond: 10}, limited, 0, "global"); got.RatePerSecond != 10 {
		t.Fatalf("global pacing on endpoint throttle = %+v", got)
	}
	if got := ActionDefenseOutcome(limited, 0, 0); got.GlobalPause != 0 || got.ChannelPause != 61000 {
		t.Fatalf("endpoint outcome = %+v", got)
	}
	globalLimit := limited
	globalLimit.RateLimitRemaining = actionTestFloatPtr(0)
	if got := ActionAdaptivePacing(ActionPacingState{RatePerSecond: 10}, globalLimit, 0, "global"); got.RatePerSecond != 5 {
		t.Fatalf("global limit pacing = %+v", got)
	}
	if got := ActionDefenseOutcome(globalLimit, 0, 0); got.GlobalPause != 61000 {
		t.Fatalf("global limit outcome = %+v", got)
	}
	low := ActionDefenseOutcome(ActionBanResponse{Error: false, Message: "OK", RateLimitRemaining: actionTestFloatPtr(0), RateLimitResetAt: actionTestFloatPtr(50000)}, 0, 1000)
	if low.Status != "succeeded" || low.GlobalPause != 51000 {
		t.Fatalf("low budget outcome = %+v", low)
	}
	permission := ActionDefenseOutcome(ActionBanResponse{Error: true, Status: 403, Message: "Not a moderator"}, 0, 1000)
	if permission.ChannelPause != 61000 || permission.GlobalPause != 0 {
		t.Fatalf("permission outcome = %+v", permission)
	}
	server := ActionBanResponse{Error: true, Status: 503, Message: "Unavailable"}
	if got := ActionDefenseOutcome(server, 0, 0); got.RetryAt != 2000 {
		t.Fatalf("server retry = %+v", got)
	}
	if got := ActionDefenseOutcome(server, 7, 0); got.Status != "failed" {
		t.Fatalf("exhausted outcome = %+v", got)
	}
}

func TestActionBanRateLimitHeaders(t *testing.T) {
	headers := http.Header{}
	headers.Set("Ratelimit-Remaining", "800")
	headers.Set("Ratelimit-Reset", "60")
	headers.Set("Retry-After", "5")
	remaining, reset, retry := ActionBanRateLimitHeaders(headers, 0)
	if remaining == nil || *remaining != 800 || reset == nil || *reset != 60000 || retry == nil || *retry != 5000 {
		t.Fatalf("limits = %v %v %v", remaining, reset, retry)
	}
	headers.Set("Retry-After", "Wed, 21 Oct 2015 07:28:00 GMT")
	_, _, retry = ActionBanRateLimitHeaders(headers, 1000)
	if retry == nil || *retry <= 0 {
		t.Fatalf("date retry = %v", retry)
	}
	headers.Set("Ratelimit-Remaining", "-1")
	headers.Set("Ratelimit-Reset", "NaN")
	remaining, reset, _ = ActionBanRateLimitHeaders(headers, 0)
	if remaining != nil || reset != nil {
		t.Fatalf("invalid limits should be nil, got %v %v", remaining, reset)
	}
}

type fakeTwitch struct {
	response platform.HelixResponse
	err      error
	calls    int
	auth     platform.TwitchAuth
	method   string
	path     string
	query    url.Values
	body     any
}

func (f *fakeTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	f.calls++
	f.auth = auth
	f.method = method
	f.path = path
	f.query = query
	f.body = body
	return f.response, f.err
}

func TestActionBanTwitchPolicyAndProviderErrors(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	clock := actionTestClock{now: now}
	headers := http.Header{}
	headers.Set("Ratelimit-Remaining", "800")
	headers.Set("Ratelimit-Reset", fmt.Sprint(now.Unix()+60))
	fake := &fakeTwitch{response: platform.HelixResponse{
		Status: 200, Header: headers, Body: []byte(`{"data":[{"user_id":"42"}]}`),
	}}
	reason := "DimaBot follow defense attack mode — café 🚀"
	result := ActionBan(context.Background(), fake, clock, "chan-é", "42", ActionBotAccountID, reason, nil)
	if result.Error || result.Message != "Success" || result.Status != 200 {
		t.Fatalf("ban result = %+v", result)
	}
	if fake.auth.Kind != platform.TwitchAuthModerator || fake.query.Get("moderator_id") != "698614112" ||
		fake.query.Get("broadcaster_id") != "chan-é" || fake.path != "moderation/bans" || fake.method != http.MethodPost {
		t.Fatalf("ban request = %+v %+v %s %s", fake.auth, fake.query, fake.path, fake.method)
	}
	encoded, _ := json.Marshal(fake.body)
	if !strings.Contains(string(encoded), reason) || !strings.Contains(string(encoded), `"user_id":"42"`) {
		t.Fatalf("ban body = %s", encoded)
	}

	limited := &fakeTwitch{response: platform.HelixResponse{
		Status: 429,
		Header: http.Header{"Ratelimit-Remaining": []string{"700"}, "Ratelimit-Reset": []string{"60"}},
		Body:   []byte(`{"message":"Demasiados baneos 🚫","error":"rate_limited"}`),
	}}
	result = ActionBan(context.Background(), limited, clock, "c", "u", ActionBotAccountID, "", nil)
	if !result.Error || result.Status != 429 || result.Message != "Demasiados baneos 🚫" || result.Type != "rate_limited" {
		t.Fatalf("rate limited result = %+v", result)
	}
	if result.RateLimitRemaining == nil || *result.RateLimitRemaining != 700 {
		t.Fatalf("rate limit header lost = %+v", result)
	}

	network := &fakeTwitch{err: errors.New("dial failed café")}
	result = ActionBan(context.Background(), network, clock, "c", "u", ActionBotAccountID, "", nil)
	if !result.Error || result.Message != "Internal server error" || result.Type != "error" || result.Status != 0 {
		t.Fatalf("network error result = %+v", result)
	}

	invalidBody := &fakeTwitch{response: platform.HelixResponse{Status: 500, Body: []byte("no-json")}}
	result = ActionBan(context.Background(), invalidBody, clock, "c", "u", ActionBotAccountID, "", nil)
	if !result.Error || result.Status != 500 || result.Message != http.StatusText(500) {
		t.Fatalf("invalid body result = %+v", result)
	}
}

func TestActionSendChatTwitchPolicyAndProviderErrors(t *testing.T) {
	fake := &fakeTwitch{response: platform.HelixResponse{
		Status: 200, Body: []byte(`{"data":[{"is_sent":true,"message_id":"m1"}]}`),
	}}
	message := "🚨 ¡Modo ataque activado! Baneando todos los follows de esta ola."
	result := ActionSendChat(context.Background(), fake, "123", message, nil)
	if result.Error || result.Message != "Message sent" || result.Status != 200 || result.Type != "success" {
		t.Fatalf("chat result = %+v", result)
	}
	if fake.auth.Kind != platform.TwitchAuthApp || fake.path != "chat/messages" {
		t.Fatalf("chat auth/path = %+v %s", fake.auth, fake.path)
	}
	encoded, _ := json.Marshal(fake.body)
	if !strings.Contains(string(encoded), message) || !strings.Contains(string(encoded), `"for_source_only":true`) ||
		!strings.Contains(string(encoded), `"sender_id":"698614112"`) {
		t.Fatalf("chat body = %s", encoded)
	}

	held := &fakeTwitch{response: platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"is_sent":false}]}`)}}
	result = ActionSendChat(context.Background(), held, "123", "hello", nil)
	if !result.Error || result.Type != "held_for_moderation" || result.Message != "Message held for moderation review by Twitch" {
		t.Fatalf("held result = %+v", result)
	}

	rejected := &fakeTwitch{response: platform.HelixResponse{Status: 400, Body: []byte(`{"error":"bad_request","message":"Mensaje inválido 世界"}`)}}
	result = ActionSendChat(context.Background(), rejected, "123", "hello", nil)
	if !result.Error || result.Status != 400 || result.Message != "Mensaje inválido 世界" || result.Type != "bad_request" {
		t.Fatalf("rejected result = %+v", result)
	}

	network := &fakeTwitch{err: errors.New("timeout")}
	result = ActionSendChat(context.Background(), network, "123", "hello", nil)
	if !result.Error || result.Status != 500 || result.Message != "Error sending Twitch chat message" {
		t.Fatalf("network chat result = %+v", result)
	}
}

func TestDecodeDefenseBaselineHandlesMalformedAndStale(t *testing.T) {
	for _, raw := range []string{"", "not-json", "null", "[]", `{"averageDaily":1}`} {
		value, _, valid := decodeDefenseBaseline(raw)
		if valid && value != nil {
			t.Fatalf("raw %q unexpectedly valid: %+v", raw, value)
		}
	}
	raw := `{"calculatedAt":1700000000000,"averageDaily":20000,"averageStream":20000,"sampleDays":30,"streamCount":30,"excludedDays":0,"attackThreshold":null}`
	value, calc, valid := decodeDefenseBaseline(raw)
	if !valid || calc != 1700000000000 || value == nil || value.AttackThreshold != nil || value.AverageDaily != 20000 {
		t.Fatalf("decoded = %+v calc=%v valid=%v", value, calc, valid)
	}
}

type actionTestClock struct{ now time.Time }

func (c actionTestClock) Now() time.Time                             { return c.now }
func (c actionTestClock) After(d time.Duration) <-chan time.Time     { return time.After(d) }
func (c actionTestClock) Sleep(context.Context, time.Duration) error { return nil }
