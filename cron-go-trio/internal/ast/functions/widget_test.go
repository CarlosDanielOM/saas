package functions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type widgetCache struct {
	t             *testing.T
	seen          map[string]bool
	rate, skipped int64
	messages      []string
	err           error
}

func (w *widgetCache) SetNX(_ context.Context, key string, value any, ttl time.Duration) *redis.BoolCmd {
	if !strings.HasPrefix(key, "widget-signal:seen:signal:v1:") || value != "1" || ttl != 24*time.Hour {
		w.t.Fatal(key, value, ttl)
	}
	exists := w.seen[key]
	if w.err == nil {
		w.seen[key] = true
	}
	return redis.NewBoolResult(!exists, w.err)
}

func (w *widgetCache) Eval(_ context.Context, script string, keys []string, args ...any) *redis.Cmd {
	if !strings.Contains(script, "'TTL'") || !strings.Contains(script, "'EXPIRE'") {
		w.t.Fatal(script)
	}
	if keys[0] == "widget-signal:skipped:42" && args[0] == 600 {
		w.skipped++
		return redis.NewCmdResult(w.skipped, w.err)
	}
	if keys[0] != "widget-signal:rate:42" || args[0] != 10 {
		w.t.Fatal(keys, args)
	}
	w.rate++
	return redis.NewCmdResult(w.rate, w.err)
}

func (w *widgetCache) Publish(_ context.Context, channel string, message any) *redis.IntCmd {
	if channel != "widget-feed" {
		w.t.Fatal(channel)
	}
	w.messages = append(w.messages, message.(string))
	return redis.NewIntResult(1, w.err)
}

func widgetExec() *ast.ExecutionContext {
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "42"
	ec.SkipFunctionPermissions = true
	ec.Authorization = &ast.Authorization{Origin: "authored"}
	ec.ScopeName = "keyword:abc"
	ec.ScopeAliases = []string{strings.Repeat("🐾", 83)}
	ec.Effect = ast.NewTwitchEffect(ast.EffectInput{ChannelID: "42",
		Origin: ast.EffectOrigin{Kind: ast.OriginChatCommand, ID: "msg", OccurredAt: "2026-01-01T00:00:00Z"},
		Actor:  ast.EffectActor{UserID: "7", DisplayName: "🧑‍🎤", Chat: &ast.EffectChat{Login: "music", Message: "feed", Badges: []ast.EffectBadge{{SetID: "lead_moderator"}, {SetID: "founder"}}}},
	}).Scope("42", "cmd:1")
	return ec
}

func TestWidgetSignalsAdmissionAndReplay(t *testing.T) {
	r := &widgetCache{t: t, seen: map[string]bool{}}
	h := widgetSignal(true, func(c *ast.Call, id ast.EffectAction, limit bool, data bson.M) {
		widgetPublish(c.Ctx, r, c.Exec.BroadcasterID, id.ActionKey, limit, data, func() int64 { return 100 })
	})
	call := &ast.Call{Ctx: t.Context(), Exec: widgetExec(), Args: []any{" Ruleta 🎡 ", "FEED", `{"fruta":"🍇"}`}}
	invoke := func() {
		if out, err := h(call); err != nil || out != "" {
			t.Fatal(out, err)
		}
	}
	invoke()
	call.Exec = widgetExec()
	invoke()
	if len(r.messages) != 1 || r.rate != 1 {
		t.Fatal(r)
	}
	msg, err := doc.Parse([]byte(r.messages[0]))
	if err != nil || doc.Int(msg, "timestamp") != 100 || doc.String(msg, "data.target") != "Ruleta 🎡" || doc.String(msg, "data.json.fruta") != "🍇" || doc.String(msg, "data.name") != "feed" || doc.String(msg, "data.source.kind") != "keyword" || doc.RuneCount(doc.String(msg, "data.source.name")) != 80 {
		t.Fatal(err, msg)
	}
	if !doc.Bool(msg, "data.user.roles.moderator") || !doc.Bool(msg, "data.user.roles.subscriber") || doc.Bool(msg, "data.user.roles.broadcaster") {
		t.Fatal(msg)
	}
	r.rate = 30
	invoke()
	if r.skipped != 1 || r.rate != 31 || len(r.messages) != 1 {
		t.Fatal(r)
	}
	call.Exec.Effect = call.Exec.Effect.Fork()
	r.err = errors.New("offline")
	invoke()
	r.err = nil
	invoke()
	invoke()
	invoke()
	if r.rate != 33 || r.skipped != 4 || len(r.messages) != 1 {
		t.Fatal(r)
	}
}

func TestWidgetSignalAuthorityAndLimits(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerWidget(registry, Deps{}); err != nil {
		t.Fatal(err)
	}
	entry, ok := registry.Lookup("widget.signal")
	if !ok {
		t.Fatal("missing signal")
	}
	for _, reason := range []string{"timer", "chat", "ai", "unverified", "channel", "platform"} {
		ec := widgetExec()
		switch reason {
		case "timer":
			ec.TimerDepth = 1
		case "chat":
			ec.SkipFunctionPermissions = false
		case "ai":
			ec.Authorization.Origin = "llm"
		case "unverified":
			ec.Effect = nil
		case "channel":
			ec.BroadcasterID = "77"
		case "platform":
			ec.Platform = "kick"
		}
		if out, err := entry.Handler(&ast.Call{Exec: ec, Args: []any{"feed"}}); err != nil || out != "Error: widget_signal_context_required" {
			t.Fatal(reason, out, err)
		}
	}
	count := 0
	h := widgetSignal(true, func(*ast.Call, ast.EffectAction, bool, bson.M) { count++ })
	ec := widgetExec()
	for _, tc := range []struct {
		args []any
		want string
	}{
		{[]any{"☀", "pet", ".", "feed"}, "Error: invalid_widget_signal_name"},
		{[]any{strings.Repeat("🎯", 81), "feed"}, "Error: invalid_widget_signal_target"},
		{[]any{"🎯", "feed", strings.Repeat("🎵", 501)}, "Error: widget_signal_too_long"},
		{[]any{strings.Repeat("🎯", 80), "feed", strings.Repeat("🎵", 500)}, ""},
		{[]any{"🎯", "feed", "."}, ""},
	} {
		if value, err := h(&ast.Call{Exec: ec, Args: tc.args}); err != nil || value != tc.want {
			t.Fatal(value, err)
		}
	}
	if count != 2 {
		t.Fatal(count)
	}
	if widgetUser(ast.EffectActor{UserID: "42"}, "42") != nil || widgetJSON("1e999") != nil || widgetJSON(`"quoted"`) != nil || widgetJSON("false") != false {
		t.Fatal("anonymous actor or JSON conversion")
	}
}
