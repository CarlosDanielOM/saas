package functions

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func petFixtureEffect(kind string) *ast.Effect {
	return ast.NewTwitchEffect(ast.EffectInput{ChannelID: "42",
		Origin: ast.EffectOrigin{Kind: kind, ID: "msg1", OccurredAt: "2026-10-22T18:00:00.000Z"},
		Actor:  ast.EffectActor{UserID: "99", DisplayName: "Zoë", Chat: &ast.EffectChat{Login: "zoe", Message: "!pet 🐾"}}})
}

func TestPetSecurityAndIdentity(t *testing.T) {
	r := ast.NewRegistry()
	if err := registerPet(r, Deps{}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range r.All() {
		if entry.Metadata.PlanTier != ast.PlanPremium || len(entry.Metadata.Surfaces) != 1 || entry.Metadata.Surfaces[0] != ast.SurfaceAuthoring {
			t.Fatal(entry)
		}
	}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID, ec.UserID, ec.UserLevel = "42", "42", 10
	ec.Authorization = &ast.Authorization{Origin: "authored"}
	ec.SkipFunctionPermissions = true
	ec.Effect = petFixtureEffect(ast.OriginChatCommand).Scope("42", "cmd:1")
	emote := bson.M{"type": "emote", "text": "猫"}
	ec.EventData = map[string]any{"chatter_user_id": "42", "message": bson.M{"fragments": bson.A{emote, emote, bson.M{"type": "emote", "text": strings.Repeat("x", 101)}}}}
	var calls []petAction
	handler := petHandler("talk", func(_ *ast.Call, a petAction) error { calls = append(calls, a); return nil })
	for _, deny := range []func(*ast.ExecutionContext){
		func(e *ast.ExecutionContext) { e.Effect = nil },
		func(e *ast.ExecutionContext) { e.Effect = petFixtureEffect(ast.OriginChatCommand) },
		func(e *ast.ExecutionContext) { e.BroadcasterID = "43" },
		func(e *ast.ExecutionContext) { e.TimerDepth = 1 },
		func(e *ast.ExecutionContext) { e.SkipFunctionPermissions = false },
		func(e *ast.ExecutionContext) { e.Authorization = &ast.Authorization{Origin: "llm"} },
		func(e *ast.ExecutionContext) { e.Platform = "kick" },
	} {
		bad := *ec
		deny(&bad)
		if got, _ := handler(&ast.Call{Exec: &bad, Args: []any{"hello"}}); got != "Error: pet_context_required" || len(calls) != 0 {
			t.Fatal(got)
		}
	}
	c := &ast.Call{Exec: ec, Args: []any{strings.Repeat("🐾", 2001)}}
	if got, _ := handler(c); got != "Error: invalid_pet_text" {
		t.Fatal(got)
	}
	c.Args = []any{"  猫 <&> 🐾 "}
	if got, err := handler(c); got != "" || err != nil || len(calls) != 1 {
		t.Fatal(got, err)
	}
	a := calls[0]
	if a.Actor.UserID != "99" || a.Actor.Chat == nil || a.Actor.Chat.Login != "zoe" || len(a.emotes) != 1 || a.emotes[0] != "猫" {
		t.Fatal(a)
	}
	retry := petFixtureEffect(ast.OriginChatCommand).Scope("42", "cmd:1")
	retry.NextPetAction("42")
	expected, _ := retry.NextPetAction("42")
	if a.ActionKey != expected.ActionKey {
		t.Fatal("ordinal mismatch")
	}
	_, hash, err := a.identityPayload()
	const wire = `{"operation":"talk","text":"猫 <&> 🐾","actor":{"userId":"99","displayName":"Zoë"},"occurredAt":"2026-10-22T18:00:00.000Z","chat":{"login":"zoe","message":"!pet 🐾","badges":[]}}`
	if err != nil || hash != fmt.Sprintf("%x", sha256.Sum256([]byte(wire))) {
		t.Fatal(hash, err)
	}
	ec.Effect = petFixtureEffect(ast.OriginTwitchEvent).Scope("42", "eventsub:1")
	ask := petHandler("ask", func(_ *ast.Call, a petAction) error {
		if a.Actor.Chat != nil || len(a.emotes) != 0 {
			t.Fatal("event gained chat authority")
		}
		return errors.New("private provider details")
	})
	if got, _ := ask(c); got != "Error: pet_admission_failed" {
		t.Fatal(got)
	}
}

type petFixture struct {
	owner                              bson.ObjectID
	tier                               string
	settings, live, asset, row, speech bson.M
	queued, ahead                      int64
	inserts, enqueues, wakes           int
	enqueueErr                         error
	race                               bool
	changeFn                           func(string, bson.M, bson.M, bool) (bson.M, error)
}

func newPetFixture() (*petFixture, petAction) {
	f := &petFixture{owner: bson.NewObjectID(), tier: "premium",
		settings: bson.M{"enabled": true, "tts": bson.M{"enabled": true}, "behavior": bson.M{"respondToChat": true, "respondToEvents": true, "maxReplyLength": 30, "queueSize": 1}, "appearance": bson.M{"kind": "png", "idleAssetId": "a", "talkingAssetId": "a"}},
		asset:    bson.M{"kind": "image", "mime": "image/png", "state": "ready", "id": "a"}}
	f.live = bson.M{"generation": 7, "lease": bson.M{"leaseId": "old", "expiresAt": f.now().Add(time.Minute)}, "activeRequestId": "other", "lastAcceptedAt": f.now()}
	identity, _ := petFixtureEffect(ast.OriginChatCommand).Scope("42", "cmd:1").NextPetAction("42")
	return f, petAction{EffectAction: identity, operation: "talk", channel: "42", text: strings.Repeat("🦊", 30)}
}
func (f *petFixture) now() time.Time     { return time.UnixMilli(1800000000000).UTC() }
func (f *petFixture) ensureIndex() error { return nil }
func (f *petFixture) one(collection string, filter bson.M, fields ...string) (bson.M, error) {
	switch collection {
	case "users":
		return bson.M{"_id": f.owner, "plan_tier": f.tier}, nil
	case "pet_settings":
		return bson.M{"settings": f.settings, "revision": 4}, nil
	case "asset_libraries":
		return bson.M{"assets": bson.A{f.asset}}, nil
	case "channel_tts_settings":
		return bson.M{"queue": bson.M{"maxItems": 2}}, nil
	case petRequests:
		if f.row != nil && filter["actionKey"] != nil && (filter["ownerId"] != f.owner.Hex() || filter["origin.id"] != "msg1" || filter["actionKey"] != f.row["actionKey"]) {
			return nil, errors.New("bad identity")
		}
		return f.row, nil
	case petRuntimes:
		return f.live, nil
	}
	return nil, nil
}
func (f *petFixture) runtime(owner, channel string) (bson.M, error) { return f.live, nil }
func (f *petFixture) count(filter bson.M) (int64, error) {
	if filter["$or"] != nil {
		return f.ahead, nil
	}
	return f.queued, nil
}
func (f *petFixture) ttsLength(channel string) (int64, error) { return f.queued, nil }
func (f *petFixture) insert(row bson.M) error {
	f.row = row
	f.inserts++
	if f.race {
		return mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000}}}
	}
	return nil
}
func (f *petFixture) change(collection string, filter, update bson.M, after bool) (bson.M, error) {
	if f.changeFn != nil {
		return f.changeFn(collection, filter, update, after)
	}
	if collection != petRequests || filter["_id"] != f.row["_id"] || filter["status"] != "queued" || !after {
		return nil, errors.New("unguarded reject")
	}
	for k, v := range doc.Map(update, "$set") {
		f.row[k] = v
	}
	return f.row, nil
}
func (f *petFixture) enqueue(row bson.M) error {
	f.speech = petLanePayload(row)
	f.enqueues++
	return f.enqueueErr
}
func (f *petFixture) notify(owner string) { f.wakes++ }

func TestPetQueueAndRedelivery(t *testing.T) {
	f, a := newPetFixture()
	if err := a.admit(f); err != nil {
		t.Fatal(err)
	}
	if f.row["lane"] != "tts" || f.row["admitted"] != false || f.row["status"] != "queued" || f.row["settingsRevision"] != 4 || f.row["generation"] != 7 || f.row["phaseDeadline"] != f.now().Add(10*time.Minute) || f.row["expiresAt"] != f.now().Add(7*24*time.Hour) {
		t.Fatal(f.row)
	}
	if !regexp.MustCompile("^PET[0-9A-F]{13}$").MatchString(doc.String(f.speech, "speechID")) || f.speech["speechID"] != f.row["ttsSpeechId"] || f.speech["timestamp"] != f.now().UnixMilli() || doc.Get(f.speech, "pet.requestId") != f.row["_id"] || doc.Get(f.speech, "pet.ownerId") != f.owner.Hex() {
		t.Fatal(f.speech)
	}
	f.tier = "free"
	if err := a.admit(f); err != nil || f.enqueues != 1 || f.inserts != 1 || f.wakes != 1 {
		t.Fatal(err)
	}
	a.text = "different"
	if err := a.admit(f); err != petError("idempotency_conflict") {
		t.Fatal(err)
	}
	f, a = newPetFixture()
	f.race = true
	if err := a.admit(f); err != nil || f.enqueues != 0 || f.inserts != 1 {
		t.Fatal(err)
	}
	f, a = newPetFixture()
	f.enqueueErr = errors.New("offline")
	if err := a.admit(f); err != petError("queue_unavailable") || f.row["status"] != "failed" || f.wakes != 0 {
		t.Fatal(err, f.row)
	}
	f, a = newPetFixture()
	a.operation = "ask"
	f.ahead = 1
	for range 2 {
		if err := a.admit(f); err != petError("queue_full") || f.row["lane"] != "independent" || f.inserts != 1 || f.enqueues != 0 {
			t.Fatal(err, f.row)
		}
	}
	f, a = newPetFixture()
	a.operation = "ask"
	a.text = strings.Repeat("ñ", 501)
	doc.Map(f.settings, "behavior")["askLane"] = "tts"
	if err := a.admit(f); err != nil || f.speech["text"] != strings.Repeat("ñ", 500) || f.row["text"] != a.text {
		t.Fatal(err)
	}
}

func TestPetBehaviorDefaults(t *testing.T) {
	disabled := petError("trigger_disabled")
	tooLong := petError("text_too_long")
	for _, tc := range []struct {
		behavior    bson.M
		length      int
		chat, event error
	}{
		{nil, 280, nil, nil},
		{bson.M{"queueSize": 2}, 281, tooLong, tooLong},
		{bson.M{"respondToChat": false}, 1, disabled, nil},
		{bson.M{"respondToEvents": false}, 1, nil, disabled},
		{bson.M{"maxReplyLength": 30}, 31, tooLong, tooLong},
	} {
		f, a := newPetFixture()
		if tc.behavior == nil {
			delete(f.settings, "behavior")
		} else {
			f.settings["behavior"] = tc.behavior
		}
		cfg, err := petConfiguration(f, f.owner, a.channel)
		if err != nil {
			t.Fatal(err)
		}
		a.text = strings.Repeat("🐾", tc.length)
		for origin, want := range map[string]error{ast.OriginChatCommand: tc.chat, ast.OriginTwitchEvent: tc.event} {
			a.Origin.Kind = origin
			if got := cfg.eligible(a); got != want {
				t.Errorf("%s %v length %d: %v, want %v", origin, tc.behavior, tc.length, got, want)
			}
		}
	}
}

func TestPetEligibility(t *testing.T) {
	for code, mutate := range map[petError]func(*petFixture, *petAction){
		"plan_required":          func(f *petFixture, a *petAction) { f.tier = "free" },
		"pet_source_disabled":    func(f *petFixture, a *petAction) { f.settings["sources"] = bson.M{"independent": false} },
		"trigger_disabled":       func(f *petFixture, a *petAction) { doc.Map(f.settings, "behavior")["respondToChat"] = false },
		"text_too_long":          func(f *petFixture, a *petAction) { a.text += "😺" },
		"appearance_unavailable": func(f *petFixture, a *petAction) { f.asset["purpose"] = "pet-mood" },
		"personality_unavailable": func(f *petFixture, a *petAction) {
			f.settings["personality"] = bson.M{"source": "profile", "profileId": "missing"}
		},
		"vts_unavailable":    func(f *petFixture, a *petAction) { f.settings["appearance"] = bson.M{"kind": "vts"} },
		"pet_unavailable":    func(f *petFixture, a *petAction) { doc.Map(f.settings, "tts")["enabled"] = false },
		"player_unavailable": func(f *petFixture, a *petAction) { doc.Map(f.live, "lease")["expiresAt"] = f.now() },
		"queue_full":         func(f *petFixture, a *petAction) { f.queued = 2 },
	} {
		f, a := newPetFixture()
		mutate(f, &a)
		if err := a.admit(f); err != code || f.inserts != 0 {
			t.Errorf("%s = %v", code, err)
		}
	}
}

func TestPetStaleLegacyClaim(t *testing.T) {
	f, a := newPetFixture()
	_, hash, _ := a.identityPayload()
	f.row = bson.M{"_id": "A", "generation": 7, "settingsRevision": 4, "admitted": false, "status": "accepted", "payloadHash": hash, "actionKey": a.ActionKey}
	previous := f.now().Add(-time.Hour)
	claim := ""
	unwound := false
	f.changeFn = func(collection string, filter, update bson.M, after bool) (bson.M, error) {
		if collection == petRequests {
			if filter["admitted"] != false || filter["status"] != "accepted" {
				t.Fatal(filter)
			}
			f.row["admitted"], f.row["status"] = true, "completed"
			return nil, nil
		}
		if filter["activeRequestId"] == nil {
			claim = doc.String(update, "$set.admissionClaimId")
			if after || claim == "" || filter["lease.leaseId"] != "old" || filter["generation"] != 7 {
				t.Fatal(filter)
			}
			return bson.M{"lastAcceptedAt": previous}, nil
		}
		if filter["admissionClaimId"] != claim || filter["activeRequestId"] != "A" || filter["lastAcceptedAt"] != f.now() || filter["lease.expiresAt"] != nil || doc.Get(update, "$set.lastAcceptedAt") != previous || len(doc.Map(update, "$set")) != 2 {
			t.Fatal(filter, update)
		}
		unwound = true
		return nil, nil
	}
	if err := a.admit(f); err != nil || !unwound || f.wakes != 1 || f.inserts != 0 {
		t.Fatal(err, unwound)
	}
}
