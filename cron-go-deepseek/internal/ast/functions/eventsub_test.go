package functions

import (
	"context"
	"math"
	"strings"
	"testing"

	"dimacron/internal/ast"
)

func chatTestEventsubRender(t *testing.T, source string, eventData map[string]any) string {
	t.Helper()
	registry := ast.NewRegistry()
	if err := chatRegisterEventsubFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("register eventsub functions: %v", err)
	}
	parsed := ast.Parse(source)
	if parsed.Error != "" {
		t.Fatalf("parse %q: %s", source, parsed.Error)
	}
	callContext := ast.NewContext()
	callContext.BroadcasterID = "channel"
	callContext.EventData = eventData
	value, err := ast.EvaluateNode(context.Background(), parsed.Ast, &ast.Call{Context: callContext}, registry)
	if err != nil {
		t.Fatalf("evaluate %q: %v", source, err)
	}
	return ValueString(value)
}

func TestChatEventsubWatchStreakAndModiversary(t *testing.T) {
	streak := map[string]any{"notice_type": "watch_streak", "watch_streak": map[string]any{"streak_count": float64(10)}}
	if got := chatTestEventsubRender(t, "Watching $(twitch.streak) streams", streak); got != "Watching 10 streams" {
		t.Fatalf("watch streak = %q", got)
	}
	if got := chatTestEventsubRender(t, "*($(twitch.streak) + 1)", streak); got != "11" {
		t.Fatalf("watch streak arithmetic = %q", got)
	}
	invalidStreaks := []map[string]any{
		nil,
		{},
		{"watch_streak": nil},
		{"watch_streak": []any{}},
		{"notice_type": "resub", "resub": map[string]any{"streak_months": 10}, "streak_months": 10},
		{"watch_streak": map[string]any{"streak_count": "12"}},
		{"watch_streak": map[string]any{"streak_count": float64(-1)}},
		{"watch_streak": map[string]any{"streak_count": 1.5}},
		{"watch_streak": map[string]any{"streak_count": math.NaN()}},
		{"watch_streak": map[string]any{"streak_count": math.Inf(1)}},
		{"watch_streak": map[string]any{"streak_count": float64(9007199254740992)}},
	}
	for _, eventData := range invalidStreaks {
		if got := chatTestEventsubRender(t, "$(twitch.streak)", eventData); got != "0" {
			t.Fatalf("invalid streak %#v = %q, want 0", eventData, got)
		}
	}
	modiversary := map[string]any{"modiversary": map[string]any{"months": float64(24)}}
	if got := chatTestEventsubRender(t, "$(twitch.modiversary)", modiversary); got != "24" {
		t.Fatalf("modiversary = %q", got)
	}
	if got := chatTestEventsubRender(t, "*($(twitch.modiversary) / 12)", modiversary); got != "2" {
		t.Fatalf("modiversary arithmetic = %q", got)
	}
	for _, eventData := range []map[string]any{
		{}, {"modiversary": nil}, {"modiversary": []any{}},
		{"resub": map[string]any{"cumulative_months": 24}},
		{"modiversary": map[string]any{"months": "24"}},
		{"modiversary": map[string]any{"months": float64(-1)}},
		{"modiversary": map[string]any{"months": 1.5}},
	} {
		if got := chatTestEventsubRender(t, "$(twitch.modiversary)", eventData); got != "0" {
			t.Fatalf("invalid modiversary %#v = %q, want 0", eventData, got)
		}
	}
	registry := ast.NewRegistry()
	if err := chatRegisterEventsubFunctions(registry, Adapters{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"twitch.streak", "twitch.modiversary"} {
		meta, ok := registry.GetMetadata(name)
		if !ok || meta.Category != "event-data" || len(meta.Surfaces) != 1 || meta.Surfaces[0] != "authoring" {
			t.Fatalf("%s metadata = %+v", name, meta)
		}
	}
}

func TestChatEventsubBanTime(t *testing.T) {
	valid := map[string]any{
		"is_permanent": false,
		"banned_at":    "2026-11-04T12:00:00.123456789Z",
		"ends_at":      "2026-11-04T12:05:00.123456789Z",
	}
	if got := chatTestEventsubRender(t, "$(ban.time)", valid); got != "300" {
		t.Fatalf("ban.time = %q", got)
	}
	if got := chatTestEventsubRender(t, "*($(ban.time) / 60)", valid); got != "5" {
		t.Fatalf("ban.time arithmetic = %q", got)
	}
	for _, eventData := range []map[string]any{
		nil,
		{},
		{"is_permanent": true, "banned_at": valid["banned_at"], "ends_at": valid["ends_at"]},
		{"banned_at": valid["banned_at"], "ends_at": valid["ends_at"]},
		{"is_permanent": false, "banned_at": nil, "ends_at": "2026-11-04T12:05:00Z"},
		{"is_permanent": false, "banned_at": "invalid", "ends_at": "2026-11-04T12:05:00Z"},
		{"is_permanent": false, "banned_at": "2026-11-04T12:05:00Z", "ends_at": "2026-11-04T12:00:00Z"},
		{"is_permanent": "false", "banned_at": "2026-11-04T12:00:00Z", "ends_at": "2026-11-04T12:05:00Z"},
	} {
		if got := chatTestEventsubRender(t, "$(ban.time)", eventData); got != "0" {
			t.Fatalf("invalid ban.time %#v = %q, want 0", eventData, got)
		}
	}
}

func TestChatEventsubEventDataFields(t *testing.T) {
	eventData := map[string]any{
		"viewers":                    float64(42),
		"raid_direction":             "outgoing",
		"to_broadcaster_user_name":   "Canal ñandú",
		"to_broadcaster_user_login":  "canal_login",
		"from_broadcaster_user_name": "Otro",
		"cheer":                      map[string]any{"bits": float64(500)},
		"message":                    map[string]any{"text": "Mensaje 😀", "fragments": []any{}},
		"tier":                       "2000",
		"cumulative_months":          "7",
		"total":                      float64(5),
		"recipient_user_name":        "ñandú",
		"progress":                   float64(25.5),
		"level":                      float64(3),
		"ends_at":                    "2026-01-02T03:04:05Z",
		"user_input":                 "texto del canje",
	}
	checks := map[string]string{
		"raid.viewers":       "42",
		"raid.channel":       "Canal ñandú",
		"raid.login":         "canal_login",
		"cheer.amount":       "500",
		"cheer.message":      "Mensaje 😀",
		"sub.tier":           "Tier 2",
		"sub.months":         "7",
		"gift.count":         "5",
		"gifted.user":        "ñandú",
		"hypetrain.progress": "25.5",
		"hypetrain.level":    "3",
		"hypetrain.end":      "2026-01-02T03:04:05Z",
		"shoutout.channel":   "Otro",
		"reward.input":       "texto del canje",
	}
	for name, want := range checks {
		if got := chatTestEventsubRender(t, "$("+name+")", eventData); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}

	incoming := map[string]any{
		"raid_direction":              "incoming",
		"from_broadcaster_user_name":  "  ",
		"from_broadcaster_user_login": "raider_login",
	}
	if got := chatTestEventsubRender(t, "$(raid.channel)", incoming); got != "raider_login" {
		t.Fatalf("blank raid channel falls back to login = %q", got)
	}
	if got := chatTestEventsubRender(t, "$(raid.login)", incoming); got != "raider_login" {
		t.Fatalf("incoming raid login = %q", got)
	}
	if got := chatTestEventsubRender(t, "$(raid.channel)", map[string]any{
		"raid_direction":              "incoming",
		"from_broadcaster_user_name":  " ",
		"from_broadcaster_user_login": " ",
	}); got != "unknown" {
		t.Fatalf("blank raid channel and login = %q", got)
	}
	if got := chatTestEventsubRender(t, "$(raid.viewers)", map[string]any{"viewers": "12.5"}); got != "12.5" {
		t.Fatalf("string viewers = %q", got)
	}

	subs := []struct {
		event map[string]any
		want  string
	}{
		{map[string]any{"tier": "Prime"}, "Prime"},
		{map[string]any{"sub_plan_name": "Twitch Prime"}, "Prime"},
		{map[string]any{"is_prime": "true"}, "Prime"},
		{map[string]any{"tier": "tier 1"}, "Tier 1"},
		{map[string]any{"sub_tier": "3000"}, "Tier 3"},
		{map[string]any{"tier": "  weird  "}, "  weird  "},
		{map[string]any{}, "unknown"},
	}
	for _, tc := range subs {
		if got := chatTestEventsubRender(t, "$(sub.tier)", tc.event); got != tc.want {
			t.Fatalf("sub.tier %#v = %q, want %q", tc.event, got, tc.want)
		}
	}

	cheerFallback := map[string]any{"cheer": map[string]any{"bits": "not-a-number"}, "bits": "99"}
	if got := chatTestEventsubRender(t, "$(cheer.amount)", cheerFallback); got != "99" {
		t.Fatalf("cheer fallback = %q", got)
	}
	if got := chatTestEventsubRender(t, "$(cheer.amount)", map[string]any{"bits": ""}); got != "0" {
		t.Fatalf("empty bits = %q", got)
	}
	if got := chatTestEventsubRender(t, "$(gift.count)", map[string]any{"total": "5.5"}); got != "0" {
		t.Fatalf("fractional gift count = %q", got)
	}
	registry := ast.NewRegistry()
	if err := chatRegisterEventsubFunctions(registry, Adapters{}); err != nil {
		t.Fatal(err)
	}
	meta, ok := registry.GetMetadata("redemption.input")
	if !ok || meta.AliasOf != "reward.input" || meta.Syntax != "reward.input" || !strings.Contains(meta.Description, "User input") {
		t.Fatalf("redemption.input metadata = %+v, ok=%v", meta, ok)
	}
}
