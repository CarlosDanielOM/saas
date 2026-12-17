package functions

import (
	"context"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func twitchRegistry(t *testing.T) *ast.Registry {
	t.Helper()
	r := ast.NewRegistry()
	d := Deps{Env: &core.Env{Clock: core.RealClock{}}}
	for _, group := range []func(*ast.Registry, Deps) error{registerTwitch, registerChannel, registerInteraction, registerClip, registerFollowage} {
		if err := group(r, d); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestTwitchGroupsCatalogAndPermissions(t *testing.T) {
	r := twitchRegistry(t)
	if len(r.All()) != 44 {
		t.Fatal(len(r.All()))
	}
	engine, err := ast.NewEngine(nil, ast.Options{Functions: r})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range r.All() {
		m := entry.Metadata
		if m == nil || m.Description == "" || m.Syntax == "" || len(m.Examples) == 0 || len(m.Keywords) == 0 {
			t.Fatal(entry.Name)
		}
		if m.RequiredLevel() == 7 {
			ec := ast.NewExecutionContext()
			ec.UserLevel = 6
			rendered, err := engine.Render(context.Background(), "$("+entry.Name+" test)", ec)
			if err != nil || !strings.Contains(rendered.Text, "permission denied") {
				t.Fatalf("%s: %v %v", entry.Name, rendered.Text, err)
			}
		}
	}
	ad, _ := r.Lookup("ad")
	cancel, _ := r.Lookup("cancel.poll")
	if ad.Metadata.AliasOf != "ad.time" || ad.Metadata.Surfaces[0] != ast.SurfaceAuthoring || !cancel.Metadata.Destructive {
		t.Fatal(ad.Metadata, cancel.Metadata)
	}
}

func TestInteractionEventConsistentReads(t *testing.T) {
	r := twitchRegistry(t)
	ec := ast.NewExecutionContext()
	ec.EventData = map[string]any{"id": "p", "title": "¡Sí! 🦊", "status": "terminated", "started_at": "2026-01-02T03:04:05Z", "ended_at": "2026-01-02T03:04:15Z", "choices": []any{
		bson.M{"id": "a", "title": "猫 🐾", "votes": 4}, bson.M{"id": "b", "title": "1", "votes": 4}, bson.M{"id": "c", "title": "C", "votes": 1}}}
	for _, test := range []struct{ name, arg, want string }{
		{"status", "", "ended"}, {"total", "", "9"}, {"result", "", ""}, {"votes", "猫 🐾", "4"}, {"tied", "", "[\"猫 🐾\",\"1\"]"}, {"options", "", "[\"猫 🐾\",\"1\",\"C\"]"}, {"votes", "3", "1"}, {"votes", "", ""},
	} {
		name := "poll." + test.name
		entry, _ := r.Lookup(name)
		got, err := entry.Handler(&ast.Call{Ctx: context.Background(), Name: name, Exec: ec, Args: []any{test.arg}})
		if err != nil || got != test.want {
			t.Fatalf("%s: got %v, %v", name, got, err)
		}
		ec.EventData = nil
	}
}

func TestInteractionEligibilityAndDeadlines(t *testing.T) {
	s := interactionFromHelix("poll", bson.M{"id": "1", "status": "ACTIVE", "started_at": "2026-01-01T00:00:00Z", "duration": 30, "choices": []any{bson.M{"title": "1", "votes": -2}, bson.M{"title": "2", "votes": 0}}}, false, 0)
	if s.read("tied", "") != "[\"1\",\"2\"]" || s.read("result", "") != "" || s.ttl(false, 0) != 5 || s.ttl(true, *s.Ends+10000) != 3600 || s.ttl(true, *s.Ends+10001) != 5 {
		t.Fatal(s)
	}
	s.Status = "canceled"
	if s.read("tied", "") != "" || s.read("total", "") != "0" {
		t.Fatal(s)
	}
	if got := interactionFromHelix("prediction", nil, false, 0); got.Status != "unavailable" || got.read("result", "") != "" {
		t.Fatal(got)
	}
	opts := []any{bson.M{"id": "a", "title": "Yes", "users": 1, "channel_points": 45}, bson.M{"id": "b", "title": "yes", "users": 3, "channel_points": 5}}
	p := interactionFromHelix("prediction", bson.M{"id": "p", "status": "RESOLVED", "outcomes": opts, "winning_outcome_id": "b"}, false, 10)
	if p.read("users", "yes") != "3" || p.read("points", "Yes") != "45" || p.read("result", "") != "yes" {
		t.Fatal(p)
	}
	if _, problem := channelWinner(opts, "YES"); !strings.HasPrefix(problem, "ambiguous") {
		t.Fatal(problem)
	}
	if winner, problem := channelWinner(opts, "2"); problem != "" || winner != "b" {
		t.Fatal(winner, problem)
	}
}

func TestChannelValidationAndVoiceOwnership(t *testing.T) {
	body, err := channelStart("owner", "poll", "🍣?;寿司 / 🍕;60;1000000")
	if err != "" || doc.String(body, "choices.0.title") != "寿司" || body["channel_points_per_vote"] != 1000000 {
		t.Fatal(body, err)
	}
	for _, input := range []string{"a;b/c;0", "a;b/c;4;-1", "a;b/c;3;0.5", "a;b/c;2;1000001", "a;b/c;3;0;0"} {
		if _, msg := channelStart("owner", "poll", input); msg == "" {
			t.Fatal(input)
		}
	}
	if channelScore("Pokémon 2", "Pokemon II") != 3 || channelScore("Game 2", "Game 20") != 0 || channelScore("V Rising", "5 Rising") != 0 {
		t.Fatal("unsafe category match")
	}
	favorites := []any{bson.M{"name": "elena", "alias": "otra", "id": "a"}, bson.M{"name": "声 🎶", "alias": "elena", "id": "b"}}
	if key, _ := channelVoice("Elena", favorites); key != "b" {
		t.Fatal(key)
	}
	if key, _ := channelVoice("声 🎶", favorites); key != "b" {
		t.Fatal(key)
	}
	if key, _ := channelVoice("b", favorites); key != "" {
		t.Fatal("raw ID accepted")
	}
	if key, _ := channelVoice("Rias Gremory", favorites); key != "rias_gremory" {
		t.Fatal(key)
	}
	gender, override := channelLegacyVoice(bson.M{"provider": "kokoro", "voices": bson.M{"kokoroDefault": "af_sky"}})
	if gender != "male" || override != "af_sky" {
		t.Fatal(gender, override)
	}
}

func TestTwitchClipAndFollowage(t *testing.T) {
	if q := clipParams("7", "90   ¡olé! 🐈"); q.Get("duration") != "30" || q.Get("title") != "¡olé! 🐈" {
		t.Fatal(q)
	}
	if q := clipParams("7", "12.5 Map"); q.Get("duration") != "12.5" {
		t.Fatal(q)
	}
	if q := clipParams("7", "Map   星"); q.Has("duration") || q.Get("title") != "Map   星" {
		t.Fatal(q)
	}
	eligible := clipEligible([]any{bson.M{"id": "a"}, nil, bson.M{"id": "b"}}, []string{"a"})
	if len(eligible) != 1 || doc.String(eligible[0], "id") != "b" {
		t.Fatal(eligible)
	}
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := followageText(start, start.Add(400*24*time.Hour+6*time.Hour)); got != "1 years, 1 months, 3 days, 6 hours" {
		t.Fatal(got)
	}
	r := twitchDecode(&twitch.Response{Status: 403, Body: []byte(`{"error":"Forbidden","message":"Missing scope","data":[{"id":"ignore"}]}`)})
	if r.first() != nil || r.problem != "Missing scope" {
		t.Fatal(r)
	}
	if twitchDecode(&twitch.Response{Status: 500, Body: []byte("gateway")}).problem != twitchInternal {
		t.Fatal("raw provider failure leaked")
	}
}
