package functions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func communityTestWidgetLookup(t *testing.T, name string) ast.Handler {
	t.Helper()
	registry := ast.NewRegistry()
	if err := registerCommunity(registry, Adapters{}); err != nil {
		t.Fatalf("registerCommunity: %v", err)
	}
	handler, _, ok := registry.Lookup(name)
	if !ok {
		t.Fatalf("%s not registered", name)
	}
	return handler
}

func TestCommunityWidgetRegistrationAndMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerCommunity(registry, Adapters{}); err != nil {
		t.Fatalf("registerCommunity: %v", err)
	}
	where := "Works in Twitch chat commands, keywords and event actions (not timers, channel-point rewards or AI requests). Widgets receive it when their widget.json uses \"signals\". Silent in chat."
	for _, tc := range []struct {
		name    string
		syntax  string
		desc    string
		example []string
	}{
		{
			"widget.signal", "widget.signal name value",
			"Sends a named signal with an optional value to the channel's Overlay Studio custom widgets; the widget's code decides what it does (a pet eats, a wheel spins, colours change). " + where + " Names: letters, digits and _ (max 40); value up to 500 characters.",
			[]string{"widget.signal hype", "widget.signal feed &p1", "widget.signal theme night"},
		},
		{
			"widget.signal.to", `widget.signal.to "layer name" name value`,
			"Like widget.signal, but only custom widget layers with this name react (quote names with spaces; published names count). " + where,
			[]string{`widget.signal.to "Chat box" focus on`, "widget.signal.to Wheel spin"},
		},
	} {
		meta, ok := registry.GetMetadata(tc.name)
		if !ok {
			t.Fatalf("%s not registered", tc.name)
		}
		if meta.Category != "overlay" || meta.PlanTier != ast.PlanFree || meta.MinUserLevel != 0 {
			t.Fatalf("%s metadata = %+v", tc.name, meta)
		}
		if meta.Syntax != tc.syntax || meta.Description != tc.desc {
			t.Fatalf("%s syntax/description mismatch: %+v", tc.name, meta)
		}
		if len(meta.Surfaces) != 1 || meta.Surfaces[0] != "authoring" {
			t.Fatalf("%s surfaces = %#v", tc.name, meta.Surfaces)
		}
		if len(meta.Examples) != len(tc.example) {
			t.Fatalf("%s examples = %#v", tc.name, meta.Examples)
		}
		for index := range tc.example {
			if meta.Examples[index] != tc.example[index] {
				t.Fatalf("%s example %d = %q", tc.name, index, meta.Examples[index])
			}
		}
		wantKeywords := []string{"widget", "custom widget", "overlay", "overlay studio", "signal", "señal", "widget personalizado", "mascota", "pet", "comando"}
		if len(meta.Keywords) != len(wantKeywords) {
			t.Fatalf("%s keywords = %#v", tc.name, meta.Keywords)
		}
		for index := range wantKeywords {
			if meta.Keywords[index] != wantKeywords[index] {
				t.Fatalf("%s keyword %d = %q", tc.name, index, meta.Keywords[index])
			}
		}
	}
}

func TestCommunityWidgetContextAndArgumentValidation(t *testing.T) {
	handler := communityTestWidgetLookup(t, "widget.signal")
	targeted := communityTestWidgetLookup(t, "widget.signal.to")
	ctx := context.Background()
	validCall := func() (*ast.Call, *ast.Context) {
		c := communityTestContext("123")
		c.EffectContext = communityTestEffect("123", "chat-command", "message-1", "2026-12-17T12:00:00Z", "77", "Viewer")
		return &ast.Call{Context: c, Env: &platform.Env{}}, c
	}

	contextCases := []struct {
		name   string
		mutate func(*ast.Context)
	}{
		{"enforce permissions", func(c *ast.Context) { c.EnforceFunctionPermissions = true }},
		{"missing authorization", func(c *ast.Context) { c.Authorization = nil }},
		{"llm origin", func(c *ast.Context) { c.Authorization.Origin = "llm" }},
		{"timer depth", func(c *ast.Context) { c.TimerDepth = 1 }},
		{"wrong platform", func(c *ast.Context) { c.Platform = "kick" }},
	}
	for _, tc := range contextCases {
		t.Run(tc.name, func(t *testing.T) {
			call, c := validCall()
			tc.mutate(c)
			value, err := handler(ctx, call, []ast.Value{"hype", "value"})
			if err != nil || value != "Error: widget_signal_context_required" {
				t.Fatalf("%s = %#v, %v", tc.name, value, err)
			}
		})
	}
	if value, err := handler(ctx, nil, nil); err != nil || value != "Error: widget_signal_context_required" {
		t.Fatalf("nil call = %#v, %v", value, err)
	}

	argCases := []struct {
		name string
		args []ast.Value
		want string
	}{
		{"bad name", []ast.Value{"bad name", "v"}, "Error: invalid_widget_signal_name"},
		{"long name", []ast.Value{strings.Repeat("a", 41), "v"}, "Error: invalid_widget_signal_name"},
		{"empty name", []ast.Value{"", "v"}, "Error: invalid_widget_signal_name"},
		{"value too long", []ast.Value{"hype", strings.Repeat("ñ", 501)}, "Error: widget_signal_too_long"},
		{"dotted name", []ast.Value{"hype", ".", "feed"}, "Error: invalid_widget_signal_name"},
	}
	for _, tc := range argCases {
		t.Run(tc.name, func(t *testing.T) {
			call, _ := validCall()
			value, err := handler(ctx, call, tc.args)
			if err != nil || value != tc.want {
				t.Fatalf("%s = %#v, %v; want %q", tc.name, value, err, tc.want)
			}
		})
	}
	// 500 multibyte runes are exactly at the UTF-8 rune boundary.
	call, _ := validCall()
	value, err := handler(ctx, call, []ast.Value{"hype", strings.Repeat("ñ", 500)})
	if err != nil || value != "" {
		t.Fatalf("500-rune value = %#v, %v", value, err)
	}

	targetCases := []struct {
		name string
		args []ast.Value
		want string
	}{
		{"blank target", []ast.Value{"   ", "hype", "v"}, "Error: invalid_widget_signal_target"},
		{"long target", []ast.Value{strings.Repeat("ñ", 81), "hype", "v"}, "Error: invalid_widget_signal_target"},
		{"dotted after target", []ast.Value{"Layer", "hype", ".", "feed"}, "Error: invalid_widget_signal_name"},
	}
	for _, tc := range targetCases {
		t.Run(tc.name, func(t *testing.T) {
			call, _ := validCall()
			value, err := targeted(ctx, call, tc.args)
			if err != nil || value != tc.want {
				t.Fatalf("%s = %#v, %v; want %q", tc.name, value, err, tc.want)
			}
		})
	}
}

func TestCommunityWidgetSignalJSONAndPublishing(t *testing.T) {
	handler := communityTestWidgetLookup(t, "widget.signal")
	fakeRedis := communityTestNewRedis()
	cache := &communityTestCache{client: fakeRedis}
	env := communityTestEnv(cache)
	c := communityTestContext("123")
	c.EffectContext = communityTestEffect("123", "chat-command", "message-1", "2026-12-17T12:00:00Z", "77", "Viewer", "moderator", "subscriber")
	c.ScopeName = "cmd"
	c.CommandName = "cmd"
	value, err := handler(context.Background(), &ast.Call{Context: c, Env: env}, []ast.Value{"hype", "ñandú", "😀", "42"})
	if err != nil || value != "" {
		t.Fatalf("widget.signal = %#v, %v", value, err)
	}
	fakeRedis.mu.Lock()
	setnxKeys := append([]string(nil), fakeRedis.setnxKeys...)
	evals := append([]communityTestEvalCall(nil), fakeRedis.evals...)
	topics := append([]string(nil), fakeRedis.topics...)
	published := append([]string(nil), fakeRedis.published...)
	fakeRedis.mu.Unlock()
	if len(setnxKeys) != 1 || !strings.HasPrefix(setnxKeys[0], "widget-signal:seen:") {
		t.Fatalf("seen keys = %#v", setnxKeys)
	}
	if len(evals) != 1 || len(evals[0].keys) != 1 || evals[0].keys[0] != "widget-signal:rate:123" ||
		len(evals[0].args) != 1 || evals[0].args[0] != "10" || !strings.Contains(evals[0].script, "INCR") {
		t.Fatalf("rate eval = %#v", evals)
	}
	if len(published) != 1 || len(topics) != 1 || topics[0] != "widget-feed" {
		t.Fatalf("published = %#v topics=%#v", published, topics)
	}
	var message struct {
		Channel string `json:"channel"`
		Type    string `json:"type"`
		Data    struct {
			ID     string         `json:"id"`
			Name   string         `json:"name"`
			Value  string         `json:"value"`
			JSON   any            `json:"json"`
			Args   []string       `json:"args"`
			At     int64          `json:"at"`
			User   map[string]any `json:"user"`
			Source map[string]any `json:"source"`
			Target any            `json:"target"`
		} `json:"data"`
		Timestamp int64 `json:"timestamp"`
	}
	if err := json.Unmarshal([]byte(published[0]), &message); err != nil {
		t.Fatalf("published JSON: %v (%s)", err, published[0])
	}
	if message.Channel != "123" || message.Type != "signal" || message.Timestamp != env.Clock.Now().UnixMilli() {
		t.Fatalf("wire envelope = %+v", message)
	}
	data := message.Data
	if data.Name != "hype" || data.Value != "ñandú 😀 42" || data.JSON != nil || len(data.Args) != 3 ||
		data.Args[0] != "ñandú" || data.Args[2] != "42" || data.At != env.Clock.Now().UnixMilli() {
		t.Fatalf("signal data = %+v", data)
	}
	if data.User["id"] != "77" || data.User["name"] != "Viewer" || data.User["login"] != "viewer" {
		t.Fatalf("signal user = %#v", data.User)
	}
	roles := data.User["roles"].(map[string]any)
	if roles["moderator"] != true || roles["subscriber"] != true || roles["broadcaster"] != false || roles["vip"] != false {
		t.Fatalf("signal roles = %#v", roles)
	}
	if data.Source["kind"] != "command" || data.Source["name"] != "cmd" || data.Target != nil {
		t.Fatalf("signal source/target = %#v/%#v", data.Source, data.Target)
	}
}

func TestCommunityWidgetDedupTargetKeywordBudgetAndRateLimit(t *testing.T) {
	handler := communityTestWidgetLookup(t, "widget.signal")
	targeted := communityTestWidgetLookup(t, "widget.signal.to")

	// Duplicate action key: two separate effects with the same origin produce the same signal key.
	fakeRedis := communityTestNewRedis()
	cache := &communityTestCache{client: fakeRedis}
	env := communityTestEnv(cache)
	for attempt := 0; attempt < 2; attempt++ {
		c := communityTestContext("123")
		c.EffectContext = communityTestEffect("123", "chat-command", "same-message", "2026-12-17T12:00:00Z", "77", "Viewer")
		value, err := handler(context.Background(), &ast.Call{Context: c, Env: env}, []ast.Value{"hype", "x"})
		if err != nil || value != "" {
			t.Fatalf("duplicate attempt %d = %#v, %v", attempt, value, err)
		}
	}
	fakeRedis.mu.Lock()
	if len(fakeRedis.setnxKeys) != 2 || len(fakeRedis.published) != 1 {
		t.Fatalf("dedup setnx=%#v published=%d", fakeRedis.setnxKeys, len(fakeRedis.published))
	}
	fakeRedis.mu.Unlock()

	// Targeted signal, keyword source and multibyte source truncation.
	fakeRedis = communityTestNewRedis()
	env = communityTestEnv(&communityTestCache{client: fakeRedis})
	c := communityTestContext("123")
	c.EffectContext = communityTestEffect("123", "chat-command", "target-message", "2026-12-17T12:00:00Z", "77", "Viewer")
	c.ScopeName = "keyword:42"
	c.ScopeAliases = []string{strings.Repeat("ñ", 90)}
	c.CommandName = ""
	value, err := targeted(context.Background(), &ast.Call{Context: c, Env: env}, []ast.Value{"Pet corner", "feed", "1"})
	if err != nil || value != "" {
		t.Fatalf("targeted signal = %#v, %v", value, err)
	}
	fakeRedis.mu.Lock()
	published := append([]string(nil), fakeRedis.published...)
	fakeRedis.mu.Unlock()
	if len(published) != 1 {
		t.Fatalf("targeted published = %#v", published)
	}
	var payload struct {
		Data struct {
			Target any            `json:"target"`
			JSON   any            `json:"json"`
			Source map[string]any `json:"source"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(published[0]), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.Target != "Pet corner" || payload.Data.JSON != float64(1) ||
		payload.Data.Source["kind"] != "keyword" || payload.Data.Source["name"] != strings.Repeat("ñ", 80) {
		t.Fatalf("targeted payload = %#v", payload.Data)
	}

	// Per-run widget signal budget: 5 publishes then the 6th is counted as skipped.
	fakeRedis = communityTestNewRedis()
	env = communityTestEnv(&communityTestCache{client: fakeRedis})
	c = communityTestContext("123")
	c.EffectContext = communityTestEffect("123", "chat-command", "budget-message", "2026-12-17T12:00:00Z", "77", "Viewer")
	for index := 0; index < 6; index++ {
		value, err := handler(context.Background(), &ast.Call{Context: c, Env: env}, []ast.Value{"hype", "v"})
		if err != nil || value != "" {
			t.Fatalf("budget call %d = %#v, %v", index, value, err)
		}
	}
	fakeRedis.mu.Lock()
	if len(fakeRedis.published) != 5 {
		t.Fatalf("budget published = %d, want 5", len(fakeRedis.published))
	}
	skippedEval := false
	for _, call := range fakeRedis.evals {
		if len(call.keys) == 1 && call.keys[0] == "widget-signal:skipped:123" && len(call.args) == 1 && call.args[0] == "600" {
			skippedEval = true
		}
	}
	fakeRedis.mu.Unlock()
	if !skippedEval {
		t.Fatal("skipped signal was not counted")
	}

	// Rate admission over 30 per 10 s drops the signal and counts it as skipped.
	fakeRedis = communityTestNewRedis()
	fakeRedis.evalReply = func(_ string, keys []string, _ []string) int64 {
		if len(keys) == 1 && strings.HasPrefix(keys[0], "widget-signal:rate:") {
			return 31
		}
		return 1
	}
	env = communityTestEnv(&communityTestCache{client: fakeRedis})
	c = communityTestContext("123")
	c.EffectContext = communityTestEffect("123", "chat-command", "rate-message", "2026-12-17T12:00:00Z", "77", "Viewer")
	value, err = handler(context.Background(), &ast.Call{Context: c, Env: env}, []ast.Value{"hype", "v"})
	if err != nil || value != "" {
		t.Fatalf("rate limited = %#v, %v", value, err)
	}
	fakeRedis.mu.Lock()
	if len(fakeRedis.published) != 0 {
		t.Fatalf("rate limited published = %d", len(fakeRedis.published))
	}
	skippedEval = false
	for _, call := range fakeRedis.evals {
		if len(call.keys) == 1 && call.keys[0] == "widget-signal:skipped:123" {
			skippedEval = true
		}
	}
	fakeRedis.mu.Unlock()
	if !skippedEval {
		t.Fatal("rate limited signal was not counted as skipped")
	}

	// Cache errors are swallowed by the handler.
	call, ctx := func() (*ast.Call, *ast.Context) {
		cc := communityTestContext("123")
		cc.EffectContext = communityTestEffect("123", "chat-command", "error-message", "2026-12-17T12:00:00Z", "77", "Viewer")
		return &ast.Call{Context: cc, Env: communityTestEnv(&communityTestCache{err: errors.New("cache down")})}, cc
	}()
	value, err = handler(context.Background(), call, []ast.Value{"hype", "v"})
	if err != nil || value != "" {
		t.Fatalf("cache error = %#v, %v", value, err)
	}
	_ = ctx
}
