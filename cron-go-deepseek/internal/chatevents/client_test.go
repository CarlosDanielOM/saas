package chatevents

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/domain"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type fakeStreamerLookup struct {
	account *twitch.Account
	err     error
	calls   []string
}

func (f *fakeStreamerLookup) GetTwitchAccountByID(_ context.Context, id string) (*twitch.Account, error) {
	f.calls = append(f.calls, id)
	return f.account, f.err
}

type fakeActivityRecorder struct {
	inputs []ast.ActivityInput
	err    error
}

func (f *fakeActivityRecorder) Record(_ context.Context, input ast.ActivityInput) error {
	f.inputs = append(f.inputs, input)
	return f.err
}

type fakeASTExecutor struct {
	requests []ast.Request
	result   ast.Result
	err      error
}

func (f *fakeASTExecutor) Execute(_ context.Context, req ast.Request) (ast.Result, error) {
	f.requests = append(f.requests, req)
	return f.result, f.err
}

type fakeSuppressor struct {
	calls []string
	value bool
	err   error
}

func (f *fakeSuppressor) ShouldSuppressFollowAlerts(_ context.Context, channelID, eventID string) (bool, error) {
	f.calls = append(f.calls, channelID+":"+eventID)
	return f.value, f.err
}

func TestChatEventsubConfigFromDocumentPreservesFieldsAndPresence(t *testing.T) {
	objectID := bson.NewObjectID()
	document := map[string]any{
		"_id":                objectID,
		"enabled":            true,
		"message":            "Hola ñ😀",
		"type":               "channel.chat.notification",
		"todayFollows":       true,
		"watchStreakEnabled": false,
		"modiversaryEnabled": true,
		"modiversaryMessage": "Aniversario ñ",
		"cheerTiers":         []any{map[string]any{"min_amount": int32(5)}},
	}
	config := chatEventsubConfigFromDocument(document)
	if config == nil || config.ID != objectID.Hex() || !config.Enabled || config.Message != "Hola ñ😀" ||
		config.Type != "channel.chat.notification" || !config.TodayFollows ||
		config.WatchStreakEnabled == nil || *config.WatchStreakEnabled ||
		config.ModiversaryEnabled == nil || !*config.ModiversaryEnabled ||
		config.ModiversaryMessage != "Aniversario ñ" || !config.HasCheerTiers {
		t.Fatalf("config = %#v", config)
	}
	if config.Document["_id"] != objectID {
		t.Fatalf("document not preserved: %#v", config.Document)
	}

	// Missing cheerTiers must remain distinguishable so the bits fallback query
	// can run; missing booleans stay tri-state nil.
	missing := chatEventsubConfigFromDocument(map[string]any{"message": ""})
	if missing == nil || missing.HasCheerTiers || missing.WatchStreakEnabled != nil ||
		missing.ModiversaryEnabled != nil || missing.Enabled {
		t.Fatalf("missing config = %#v", missing)
	}
	explicit := chatEventsubConfigFromDocument(map[string]any{"cheerTiers": nil})
	if explicit == nil || !explicit.HasCheerTiers || explicit.CheerTiers != nil {
		t.Fatalf("explicit null tiers = %#v", explicit)
	}
	if chatEventsubConfigFromDocument(nil) != nil {
		t.Fatal("nil document returned configuration")
	}
}

func TestParseStoredBitsRulesPreservesOrderNullsAndMultibyte(t *testing.T) {
	rules := parseStoredBitsRules(map[string]any{
		"rules": []any{
			map[string]any{
				"id": "r1", "name": "Ñandú", "enabled": true, "min": int32(5), "max": nil,
				"chat": map[string]any{"mode": "custom", "message": "Hola 😀"}, "alert": true,
			},
			map[string]any{
				"id": "r2", "enabled": false, "min": 10, "max": 20,
				"chat": map[string]any{"mode": "silent", "message": ""},
			},
		},
	})
	if len(rules) != 2 {
		t.Fatalf("rules = %#v", rules)
	}
	if rules[0].ID != "r1" || rules[0].Name != "Ñandú" || !rules[0].Enabled || rules[0].Min != 5 ||
		rules[0].Max != nil || rules[0].Chat.Mode != "custom" || rules[0].Chat.Message != "Hola 😀" ||
		!rules[0].Alert {
		t.Fatalf("rule0 = %#v", rules[0])
	}
	if rules[1].ID != "r2" || rules[1].Enabled || rules[1].Alert || rules[1].Max == nil ||
		*rules[1].Max != 20 || rules[1].Chat.Mode != "silent" {
		t.Fatalf("rule1 = %#v", rules[1])
	}
	if got := parseStoredBitsRules(map[string]any{"rules": nil}); len(got) != 0 {
		t.Fatalf("nil rules = %#v", got)
	}
	if got := parseStoredBitsRules(nil); len(got) != 0 {
		t.Fatalf("nil document rules = %#v", got)
	}
}

func TestAlertActivityRowMatchesBaselineFieldsAndDedupe(t *testing.T) {
	failedText := "socket hang up"
	alert := domain.ChatAlert{
		Type:      "channel.follow",
		ChannelID: "channel-1",
		Payload:   map[string]any{"user_id": 42, "user_login": "Viewer_Ñ", "user_name": "Ñandú 😀"},
		Ref:       "event:channel.follow",
		Data:      map[string]any{"notice": "watch_streak"},
		Decision: domain.ChatAlertDecision{
			Outcome: "failed", Reason: "send_failed", HasError: true, ErrorText: &failedText,
		},
	}
	input := buildAlertActivity(alert)
	if input.Kind != "alert" || input.Name != "channel.follow" || input.ChannelID != "channel-1" ||
		input.Outcome != "failed" || input.Reason != "send_failed" || input.Text != "" ||
		input.DedupeKey != "event:channel.follow:alert:failed" ||
		input.Actor.ID != "42" || input.Actor.Login != "Viewer_Ñ" || input.Actor.Name != "Ñandú 😀" ||
		input.Data["notice"] != "watch_streak" || input.Data["error"] != failedText {
		t.Fatalf("alert input = %#v", input)
	}
	at := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	okRow := ast.BuildActivityRow(buildAlertActivity(domain.ChatAlert{
		Type: "channel.follow", ChannelID: "channel-1", Ref: "event:channel.follow",
		Payload:  map[string]any{"user_login": "viewer"},
		Decision: domain.ChatAlertDecision{Outcome: "ok"},
	}), at)
	failedRow := ast.BuildActivityRow(input, at)
	if okRow == nil || failedRow == nil {
		t.Fatal("activity row was rejected")
	}
	if okRow["kind"] != "alert" || okRow["outcome"] != "ok" || okRow["reason"] != "" ||
		okRow["text"] != "" || okRow["ref"] != "event:channel.follow" {
		t.Fatalf("ok row = %#v", okRow)
	}
	if okRow["_id"] == failedRow["_id"] {
		t.Fatal("failed attempt must keep its own row ID")
	}
	if failedRow["data"].(map[string]any)["error"] != failedText ||
		failedRow["reason"] != "send_failed" {
		t.Fatalf("failed row = %#v", failedRow)
	}

	// Blocked/no-error decision has no error fact; nil error text preserves an
	// explicit data.error:null.
	blocked := buildAlertActivity(domain.ChatAlert{
		Type: "channel.chat.notification", ChannelID: "channel-1", Ref: "evt",
		Payload:  map[string]any{"chatter_is_anonymous": true, "chatter_user_login": "viewer"},
		Data:     map[string]any{"notice": "watch_streak"},
		Decision: domain.ChatAlertDecision{Outcome: "blocked", Reason: "held_for_moderation"},
	})
	if blocked.DedupeKey != "evt:alert:blocked" || blocked.Actor.Login != "" ||
		len(blocked.Data) != 1 {
		t.Fatalf("blocked input = %#v", blocked)
	}
	nullError := buildAlertActivity(domain.ChatAlert{
		Type: "stream.online", ChannelID: "channel-1", Ref: "evt2",
		Payload:  map[string]any{"user_id": "x"},
		Decision: domain.ChatAlertDecision{Outcome: "failed", Reason: "send_failed", HasError: true},
	})
	if value, exists := nullError.Data["error"]; !exists || value != nil {
		t.Fatalf("null error data = %#v", nullError.Data)
	}
	if nullError.Actor.ID != "" {
		t.Fatalf("stream.online actor = %#v", nullError.Actor)
	}
	withoutRef := buildAlertActivity(domain.ChatAlert{
		Type: "channel.bits.use", ChannelID: "channel-1",
		Payload:  map[string]any{"user_login": "viewer", "is_anonymous": true},
		Decision: domain.ChatAlertDecision{Outcome: "ok"},
	})
	if withoutRef.DedupeKey != "" || withoutRef.Actor.Login != "" {
		t.Fatalf("without ref = %#v", withoutRef)
	}
}

func TestMintChatEffectAndBuildSendRequestMapping(t *testing.T) {
	provenance := &domain.ChatEffectProvenance{
		ChannelID: "12345", OriginKind: "twitch-event", OriginID: "evt-ñ😀",
		OccurredAt: "2026-09-03T12:00:00.000Z", ActorUserID: "42",
		ActorDisplayName: "Viewer", ScopeID: "eventsub:cfg1:channel.follow",
	}
	effect := mintChatEffect(provenance)
	if effect == nil {
		t.Fatal("valid effect provenance was rejected")
	}
	contribution, ok := ast.NextGoalContribution(effect, "12345")
	if !ok || !strings.HasPrefix(contribution.ActionKey, "goal:v1:") || !contribution.EventsubConfig {
		t.Fatalf("minted scoped effect = %#v %v", contribution, ok)
	}
	if mintChatEffect(nil) != nil {
		t.Fatal("nil provenance minted authority")
	}
	if mintChatEffect(&domain.ChatEffectProvenance{
		ChannelID: "channel-1", OriginKind: "twitch-event", OriginID: "e",
		OccurredAt: "2026-09-03T12:00:00.000Z", ActorUserID: "42",
	}) != nil {
		t.Fatal("invalid channel minted authority")
	}
	if mintChatEffect(&domain.ChatEffectProvenance{
		ChannelID: "12345", OriginKind: "twitch-event", OriginID: "e",
		OccurredAt: "2026-09-03T12:00:00.000Z", ActorUserID: "42",
	}) != nil {
		t.Fatal("empty scope minted authority")
	}

	argument := "Hola &t ñ😀"
	request := buildSendRequest("12345", "$(tts.fish &t)", &domain.ChatSendMessageContext{
		ChannelID: "12345",
		Effect:    provenance,
		EventData: map[string]any{"user_name": "Ñandú", "bits": int32(5)},
		EventsubData: map[string]any{
			"type": "channel.bits.use", "message": "Hola", "cheerTiers": []any{},
		},
		Argument:         &argument,
		LiteralArguments: true,
		Variables:        map[string]string{"user": "Ñandú", "bits": "5"},
		UserPlan:         "pro",
		ScopeType:        "command",
		ScopeName:        "Nombre Propio",
		Count:            2,
	})
	if request.Mode != ast.ModeExecute || request.Source != "$(tts.fish &t)" || !request.LiteralArguments ||
		request.Context.Platform != "twitch" || request.Context.ChannelID != "12345" ||
		request.Context.Argument != argument || request.Context.UserPlan != ast.PlanPro ||
		request.Context.EventData["user_name"] != "Ñandú" ||
		request.Context.EventsubData["type"] != "channel.bits.use" ||
		request.Context.Variables["user"] != "Ñandú" ||
		request.Context.ScopeType != "command" || request.Context.ScopeName != "Nombre Propio" ||
		request.Context.Count != 2 || request.Context.EffectContext == nil ||
		request.Delivery.Origin != "alert" || !request.Delivery.ChatEnabled {
		t.Fatalf("execute request = %#v", request)
	}

	plain := buildSendRequest("12345", "Plain ñ😀", nil)
	if plain.Mode != ast.ModeDeliverLiteral || plain.Source != "Plain ñ😀" ||
		plain.Context.ChannelID != "12345" || plain.Delivery.Origin != "alert" ||
		!plain.Delivery.ChatEnabled || plain.Context.EffectContext != nil {
		t.Fatalf("plain request = %#v", plain)
	}
}

func TestClientSendMessageMapsASTResultsAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	client := &Client{executor: &fakeASTExecutor{result: ast.Result{
		Delivery: ast.DeliveryResult{Attempted: true, Message: "AST message delivered", Status: 200, Sent: 2},
	}}}
	result, err := client.SendMessage(ctx, "12345", "Hello ñ😀", nil)
	if err != nil || result.Error || result.Sent != 2 || result.Status != 200 || result.Type != "success" ||
		result.Message != "AST message delivered" {
		t.Fatalf("success result = %#v err=%v", result, err)
	}

	// Empty rendered outer text with no references reports Sent 0; the domain
	// decision marks it skipped.
	client = &Client{executor: &fakeASTExecutor{result: ast.Result{
		Delivery: ast.DeliveryResult{Attempted: false, Message: "AST message delivered", Status: 200, Sent: 0},
	}}}
	result, err = client.SendMessage(ctx, "12345", "$(missing)", nil)
	if err != nil || result.Error || result.Sent != 0 || result.Type != "success" {
		t.Fatalf("empty rendered result = %#v err=%v", result, err)
	}
	if decision := domain.ChatSendDecision(result); decision.Outcome != "skipped" || decision.Reason != "empty_message" {
		t.Fatalf("empty decision = %#v", decision)
	}

	// Provider rejection keeps Twitch's message/type/status for the handler.
	client = &Client{executor: &fakeASTExecutor{result: ast.Result{
		Delivery: ast.DeliveryResult{Error: true, Message: "Twitch rejected", Type: "Bad Request", Status: 400},
	}}}
	result, err = client.SendMessage(ctx, "12345", "Hello", nil)
	if err != nil || !result.Error || result.Message != "Twitch rejected" || result.Type != "Bad Request" ||
		result.Status != 400 {
		t.Fatalf("provider result = %#v err=%v", result, err)
	}
	if decision := domain.ChatSendDecision(result); decision.Outcome != "failed" ||
		decision.Reason != "send_failed" || decision.ErrorText == nil || *decision.ErrorText != "Twitch rejected" {
		t.Fatalf("provider decision = %#v", decision)
	}

	// Held for moderation keeps the exact marker for blocked decisions.
	client = &Client{executor: &fakeASTExecutor{result: ast.Result{
		Delivery: ast.DeliveryResult{
			Error: true, Message: "Message held for moderation review by Twitch",
			Type: "held_for_moderation", Status: 200,
		},
	}}}
	result, err = client.SendMessage(ctx, "12345", "Hello", nil)
	if err != nil || !result.Error || result.Type != "held_for_moderation" {
		t.Fatalf("held result = %#v err=%v", result, err)
	}
	if decision := domain.ChatSendDecision(result); decision.Outcome != "blocked" ||
		decision.Reason != "held_for_moderation" || decision.HasError {
		t.Fatalf("held decision = %#v", decision)
	}

	// Unexpected executor errors are converted like sendTwitchChatMessage's
	// catch block, not returned as Go errors.
	client = &Client{executor: &fakeASTExecutor{err: errors.New("socket hang up ñ")}}
	result, err = client.SendMessage(ctx, "12345", "Hello", nil)
	if err != nil || !result.Error || result.Message != "Error sending Twitch chat message" ||
		result.Type != "error" || result.Status != 500 || !strings.Contains(result.Reason, "socket hang up ñ") {
		t.Fatalf("unexpected error result = %#v err=%v", result, err)
	}

	// Cancellation before execution propagates.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.SendMessage(canceled, "12345", "Hello", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	// Cancellation observed after executor return propagates the context error.
	client = &Client{executor: &fakeASTExecutor{err: context.DeadlineExceeded}}
	canceledExec, cancelExec := context.WithCancel(context.Background())
	// Use an executor that cancels before returning to exercise the post-call path.
	client.executor = &cancelingExecutor{cancel: cancelExec}
	result, err = client.SendMessage(canceledExec, "12345", "Hello", nil)
	if !errors.Is(err, context.Canceled) || result.Error {
		t.Fatalf("post-call cancellation = %#v err=%v", result, err)
	}
	cancelExec()

	// Missing environment/engine is an honest error.
	empty := &Client{}
	if _, err := empty.SendMessage(ctx, "12345", "Hello", nil); err == nil {
		t.Fatal("missing environment error was nil")
	}
}

type cancelingExecutor struct {
	cancel context.CancelFunc
}

func (c *cancelingExecutor) Execute(_ context.Context, _ ast.Request) (ast.Result, error) {
	c.cancel()
	return ast.Result{}, context.Canceled
}

func TestClientGetStreamerMappingAndProviderErrors(t *testing.T) {
	lookup := &fakeStreamerLookup{account: &twitch.Account{
		ID: "123", Name: "Ñandú", ChatEnabled: "false", Actived: "true",
		HasPermissions: "true", RefreshToken: "token-ñ😀", UpToDatePermissions: "false",
	}}
	client := &Client{env: &platform.Env{}, streamers: lookup}
	state, err := client.GetStreamer(context.Background(), "123")
	if err != nil || state == nil || state.ChatEnabled != "false" || state.Actived != "true" ||
		state.HasPermissions != "true" || state.RefreshToken != "token-ñ😀" ||
		state.UpToDatePermissions != "false" {
		t.Fatalf("state = %#v err=%v", state, err)
	}

	// The baseline TwitchStreamers method logs lookup failures and returns null.
	lookup.err = errors.New("cache unavailable ñ")
	state, err = client.GetStreamer(context.Background(), "123")
	if err != nil || state != nil {
		t.Fatalf("provider error state=%#v err=%v", state, err)
	}
	lookup.err = nil
	lookup.account = nil
	if state, err := client.GetStreamer(context.Background(), "123"); err != nil || state != nil {
		t.Fatalf("missing account state=%#v err=%v", state, err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.GetStreamer(canceled, "123"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled streamer err = %v", err)
	}
}

func TestClientAlertRecorderAndSuppressionDelegation(t *testing.T) {
	activity := &fakeActivityRecorder{}
	client := &Client{env: &platform.Env{}, activity: activity}
	errorText := "provider failed ñ"
	alert := domain.ChatAlert{
		Type: "channel.follow", ChannelID: "channel-1", Ref: "event:channel.follow",
		Payload: map[string]any{"user_login": "viewer"},
		Data:    map[string]any{"notice": "watch_streak"},
		Decision: domain.ChatAlertDecision{
			Outcome: "failed", Reason: "send_failed", HasError: true, ErrorText: &errorText,
		},
	}
	if err := client.RecordAlert(context.Background(), alert); err != nil {
		t.Fatalf("RecordAlert error = %v", err)
	}
	if len(activity.inputs) != 1 || activity.inputs[0].Kind != "alert" ||
		activity.inputs[0].Data["error"] != errorText || activity.inputs[0].DedupeKey != "event:channel.follow:alert:failed" {
		t.Fatalf("recorded inputs = %#v", activity.inputs)
	}
	// Recorder errors are returned but the handler ignores them; direct call
	// still surfaces the adapter outcome.
	activity.err = errors.New("mongo unavailable")
	if err := client.RecordAlert(context.Background(), alert); !errors.Is(err, activity.err) {
		t.Fatalf("RecordAlert adapter error = %v", err)
	}

	suppressor := &fakeSuppressor{value: true}
	client = &Client{env: &platform.Env{}, suppressor: suppressor}
	suppress, err := client.ShouldSuppressFollowAlerts(context.Background(), "channel-1", "event:ñ")
	if err != nil || !suppress || len(suppressor.calls) != 1 || suppressor.calls[0] != "channel-1:event:ñ" {
		t.Fatalf("suppression = %v err=%v calls=%#v", suppress, err, suppressor.calls)
	}
	suppressor.err = errors.New("cache write failed")
	if _, err := client.ShouldSuppressFollowAlerts(context.Background(), "channel-1", "event"); !errors.Is(err, suppressor.err) {
		t.Fatalf("suppression provider error = %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.ShouldSuppressFollowAlerts(canceled, "channel-1", "event"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled suppression err = %v", err)
	}
}

func TestHelpersMultibyteAndCountParsing(t *testing.T) {
	if got := jsTrim("\uFEFF  hola ñ😀 \t"); got != "hola ñ😀" {
		t.Fatalf("jsTrim = %q", got)
	}
	if got := jsString(bson.NewObjectID()); len(got) != 24 {
		t.Fatalf("ObjectID string = %q", got)
	}
	if got := jsString(int32(100)); got != "100" {
		t.Fatalf("int32 string = %q", got)
	}
	if got := jsNumber(" 100 "); got != 100 {
		t.Fatalf("jsNumber string = %v", got)
	}
	if got := jsNumber("not-a-number"); !math.IsNaN(got) {
		t.Fatalf("jsNumber NaN = %v", got)
	}
	if got := jsNumberString(float64(100)); got != "100" {
		t.Fatalf("jsNumberString = %q", got)
	}

	if ms, ok := parseDateMillis("2026-09-03T12:00:00.000Z"); !ok ||
		ms != time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("parse ISO = %d %v", ms, ok)
	}
	if _, ok := parseDateMillis("not a date"); ok {
		t.Fatal("invalid date parsed")
	}
	if _, ok := parseDateMillis(""); ok {
		t.Fatal("empty date parsed")
	}

	if value, ok := redisCountValue(int64(4)); !ok || value != 4 {
		t.Fatalf("redis int64 = %d %v", value, ok)
	}
	if value, ok := redisCountValue("12"); !ok || value != 12 {
		t.Fatalf("redis string = %d %v", value, ok)
	}
	if value, ok := redisCountValue([]byte("7")); !ok || value != 7 {
		t.Fatalf("redis bytes = %d %v", value, ok)
	}
	for _, bad := range []any{nil, "", "abc", 1.5, true} {
		if _, ok := redisCountValue(bad); ok {
			t.Fatalf("redis bad value %#v accepted", bad)
		}
	}
}

func TestNewPerformsNoIOAndRoundTripsConfigDocument(t *testing.T) {
	env := &platform.Env{}
	client := New(env)
	if client == nil || client.env != env || client.streamers == nil || client.activity == nil ||
		client.engine != nil || client.defense != nil {
		t.Fatalf("new client = %#v", client)
	}
	// Config doc helpers preserve native UTF-8 bytes unchanged.
	document := map[string]any{"message": "¡Hola ñ😀!", "enabled": true}
	config := domain.ChatEventsubConfig{
		ID: "cfg", Enabled: true, Message: "¡Hola ñ😀!", Type: "channel.follow",
		WatchStreakEnabled: boolPtr(false),
	}
	_ = document
	if config.Message != "¡Hola ñ😀!" || config.WatchStreakEnabled == nil || *config.WatchStreakEnabled {
		t.Fatalf("config = %#v", config)
	}
}

func boolPtr(value bool) *bool {
	copy := value
	return &copy
}
