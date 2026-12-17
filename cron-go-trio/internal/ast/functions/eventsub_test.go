package functions

import (
	"math"
	"testing"

	"dimacron/internal/ast"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestEventsubCatalogAndPayload(t *testing.T) {
	r := ast.NewRegistry()
	if err := registerEventsub(r, Deps{}); err != nil {
		t.Fatal(err)
	}
	engine, err := ast.NewEngine(nil, ast.Options{Functions: r})
	if err != nil {
		t.Fatal(err)
	}
	ec := ast.NewExecutionContext()
	ec.EventData = map[string]any{
		"is_permanent": false, "banned_at": "2026-11-04T12:00:00.123456789Z", "ends_at": "2026-11-04T13:05:00.623000001+01:00",
		"modiversary": bson.M{"months": int32(12)}, "watch_streak": bson.D{{Key: "streak_count", Value: 10}},
		"raid_direction": "outgoing", "from_broadcaster_user_name": "Ángel", "to_broadcaster_user_login": "luna", "to_broadcaster_user_name": "月 🌙", "viewers": "0x10",
		"cheer": bson.M{"bits": 200}, "bits": "1", "message": map[string]any{"text": "  cheers! "},
		"tier": "Tier _- 2", "cumulative_months": "bad", "streak_months": " 7 ", "recipient_user_login": "viewer", "user_login": "sender",
		"progress": math.Inf(1), "total": "5", "level": 2.5, "user_input": "\ufeff", "reward_input": " $(chat.send literal) ✨ ",
	}
	want := map[string]string{
		"ban.time": "301", "twitch.modiversary": "12", "twitch.streak": "10", "raid.channel": "月 🌙", "raid.login": "luna", "raid.viewers": "16",
		"cheer.amount": "200", "cheer.message": "  cheers! ", "sub.tier": "Tier 2", "sub.months": "7", "gifted.user": "viewer", "gift.count": "5",
		"hypetrain.progress": "5", "hypetrain.level": "2.5", "hypetrain.end": "2026-11-04T13:05:00.623000001+01:00", "shoutout.channel": "Ángel",
		"reward.input": " $(chat.send literal) ✨ ", "redemption.input": " $(chat.send literal) ✨ ",
	}
	if len(r.All()) != len(want) {
		t.Fatalf("got %d entries", len(r.All()))
	}
	for name, expected := range want {
		entry, ok := r.Lookup(name)
		if !ok || entry.Metadata.Category != "event-data" || len(entry.Metadata.Surfaces) != 1 || entry.Metadata.Surfaces[0] != ast.SurfaceAuthoring {
			t.Fatalf("missing metadata for %s", name)
		}
		if name == "redemption.input" && (entry.Metadata.AliasOf != "reward.input" || entry.Metadata.Syntax != "reward.input") {
			t.Fatal(entry.Metadata)
		}
		out, err := engine.Render(t.Context(), "$("+name+")", ec)
		if err != nil || out.Text != expected {
			t.Errorf("%s = %q, %v, want %q", name, out.Text, err, expected)
		}
	}
}

func TestEventsubStrictNoticesAndFallbacks(t *testing.T) {
	for _, value := range []any{"12", -1, 1.5, math.NaN(), math.Inf(1), float64(1 << 53), nil, true, []any{12}} {
		data := map[string]any{"streak_months": 42, "watch_streak": bson.M{"streak_count": value}, "modiversary": bson.M{"months": value}}
		for _, field := range []string{"watch_streak.streak_count", "modiversary.months"} {
			if got := eventsubCount(field)(data); got != "0" {
				t.Errorf("%s = %s for %v", field, got, value)
			}
		}
	}
	for _, data := range []map[string]any{
		nil, {"is_permanent": true, "banned_at": "2020", "ends_at": "2021"}, {"is_permanent": "false", "banned_at": "2020", "ends_at": "2021"},
		{"is_permanent": false, "banned_at": "bad", "ends_at": "2021"}, {"is_permanent": false, "banned_at": "2021", "ends_at": "2020"},
	} {
		if eventsubBanTime(data) != "0" {
			t.Fatal(data)
		}
	}
	for _, tc := range []struct {
		data map[string]any
		want string
	}{
		{nil, "unknown"}, {map[string]any{"sub_tier": "3000", "prime": " TRUE "}, "Prime"},
		{map[string]any{"tier": "1000", "is_prime": false, "prime": true}, "Tier 1"},
		{map[string]any{"tier": "2000", "subscription_plan_name": "Twitch Prime"}, "Prime"},
		{map[string]any{"tier": " 礼物 "}, " 礼物 "},
	} {
		if got := eventsubTier(tc.data); got != tc.want {
			t.Fatal(got, tc)
		}
	}
	if eventsubBits(map[string]any{"cheer": bson.M{"bits": "110"}, "bits": "5"}) != "5" || eventsubGiftCount(map[string]any{"total": "5.5"}) != "0" {
		t.Fatal("incorrect numeric coercion")
	}
}
