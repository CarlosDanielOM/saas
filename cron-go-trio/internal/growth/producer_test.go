package growth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var testKey = strings.Repeat("🔑", 8)
var epoch = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

type fixedClock struct{ core.RealClock }

func (fixedClock) Now() time.Time { return epoch }

func TestFramedMultibyteID(t *testing.T) {
	// Five parts after the domain. The stream slot is absent.
	message := "\x01\x00\x00\x00\x14dima-growth/v1/event" +
		"\x01\x00\x00\x00\x0bmodule_used" +
		"\x01\x00\x00\x00\x06twitch" +
		"\x01\x00\x00\x00\x06é🌊" +
		"\x00\x01\x00\x00\x00\x03猫"
	h := hmac.New(sha256.New, []byte(testKey))
	h.Write([]byte(message))
	if got := mac(testKey, "event", "module_used", "twitch", "é🌊", "", "猫"); got != hex.EncodeToString(h.Sum(nil)) {
		t.Fatal("incorrect UTF-8 framing")
	}
	if Receipt("a", nil) != "" || Receipt("a\n") != "" || Receipt("\xff") != "" || Receipt(strings.Repeat("猫", 400)) == "" || Receipt(strings.Repeat("猫", 401)) != "" {
		t.Fatal("receipt validation")
	}
	id := bson.NewObjectID()
	if Receipt(id, int64(1234567890123)) != id.Hex()+"/1234567890123" {
		t.Fatal("timer receipt", Receipt(id, int64(1234567890123)))
	}
}

func TestRuntimeIdentityAndPrivacy(t *testing.T) {
	c := New(&core.Env{Vars: core.MapVars{"CRON_SUPERVISOR": "true", "GROWTH_HMAC_KEY": testKey}, Clock: fixedClock{}})
	defer c.Close(context.Background())
	account := M{"type": "twitch", "id": "é🌊", "actived": true, "has_permissions": true}
	user := M{"_id": "owner", "accounts": bson.A{account}, "plan_tier": "premium"}
	m := M{"type": "module_used", "module": "timers", "receipt": "猫"}
	e, _, err := c.event("twitch", "é🌊", "abc", m, epoch, user)
	if err != nil {
		t.Fatal(err)
	}
	body, err := serialize(e)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"event_id":"` + mac(testKey, "event", "module_used", "twitch", "é🌊", "", "timers/猫")[:32] + `","occurred_at":"2026-12-13T12:00:00.000Z","type":"module_used","platform":"twitch","channel_ref":"` + mac(testKey, "channel", "twitch", "é🌊") + `","scope":"authorized","module":"timers","creator_ref":"` + mac(testKey, "creator", "owner") + `","stream_ref":"` + mac(testKey, "stream", "twitch", "é🌊", "abc") + `","plan_at_use":"premium"}`
	if body != want {
		t.Fatalf("wire mismatch %s", body)
	}
	e["raw"] = "private"
	if _, err = serialize(e); err == nil {
		t.Fatal("accepted private metadata")
	}
	delete(e, "raw")
	e["command_kind"] = "custom"
	if _, err = serialize(e); err == nil {
		t.Fatal("accepted foreign module field")
	}
	m["creator_ref"] = strings.Repeat("a", 64)
	if _, _, err = c.event("twitch", "é🌊", "abc", m, epoch, user); err == nil {
		t.Fatal("spoofed creator")
	}
	account["account_role"] = "bot"
	if broadcaster(user, "twitch", "é🌊", true) != nil {
		t.Fatal("bot attributed as broadcaster")
	}
}

func TestTTSVoiceTiers(t *testing.T) {
	c := &Client{key: testKey}
	user := M{"_id": "owner", "accounts": bson.A{M{"type": "twitch", "id": "55", "chat_enabled": true}}}
	for provider, tier := range map[string]string{"kokoro": "standard", "minimax": "quality", "fish": "ai"} {
		m := ttsCompleted("speech-1", provider, "hola 👋🏽", "chat-command", 2)
		e, _, err := c.event("twitch", "55", "", m, epoch, user)
		if err != nil || e["voice_tier"] != tier || e["tts_characters"] != 7 || e["credits_spent"] != int64(2) ||
			e["event_id"] != mac(testKey, "event", "module_used", "twitch", "55", "", "tts/speech-1")[:32] {
			t.Fatalf("incorrect %s completion: %v, %v", provider, e, err)
		}
		if _, err := serialize(e); err != nil {
			t.Fatalf("rejected %s: %v", tier, err)
		}
		e["voice_tier"] = "minimax"
		if _, err := serialize(e); err == nil {
			t.Fatal("accepted raw provider as a voice tier")
		}
	}
}

func TestObservationThrottleAndBounds(t *testing.T) {
	c := New(&core.Env{Vars: core.MapVars{}, Clock: fixedClock{}})
	defer c.Close(context.Background())
	a := observation{"key", "enabled/free/id", epoch.UnixMilli()}
	b := a
	b.at += 569999
	if !c.claim(a) || c.claim(b) {
		t.Fatal("repeat accepted")
	}
	b.at++
	if !c.claim(b) {
		t.Fatal("jitter boundary")
	}
	c.release(a)
	if c.claim(b) {
		t.Fatal("stale release removed a newer observation")
	}
	b.state = "disabled/free/id"
	if !c.claim(b) {
		t.Fatal("state change throttled")
	}
	c.release(b)
	if !c.claim(b) {
		t.Fatal("failed save not released")
	}
	if !fresh(epoch, epoch.Add(-10*time.Minute)) || fresh(epoch, epoch.Add(121*time.Second)) || realStream("stream-1-2") {
		t.Fatal("invalid freshness")
	}
	s := M{"status": "orphaned", "closure_source": "snapshot", "last_seen_live_at": epoch.Add(-time.Millisecond)}
	if covers(s, epoch) {
		t.Fatal("snapshot over-attribution")
	}
	s["status"] = "live"
	s["last_seen_live_at"] = epoch.Add(-21 * time.Minute)
	if covers(s, epoch) {
		t.Fatal("stale live attribution")
	}
	if botState(M{"chat_enabled": false}) != "unknown" || botState(M{"chat_enabled": false, "actived": false}) != "disabled" {
		t.Fatal("missing account flags")
	}
}

func TestOptOutDuringInsertAndHealthRecovery(t *testing.T) {
	c := New(&core.Env{Vars: core.MapVars{}, Clock: fixedClock{}})
	defer c.Close(context.Background())
	blocked, scrubbed := false, false
	gate := func() (bool, error) { return blocked, nil }
	scrub := func() error { scrubbed = true; return nil }
	saved, err := c.persist(gate, func() (string, error) { blocked = true; return "queued", nil }, scrub)
	if saved || err != nil || !scrubbed {
		t.Fatal("concurrent opt-out did not scrub")
	}
	saved, err = c.persist(gate, func() (string, error) { t.Fatal("insert after veto"); return "", nil }, scrub)
	if saved || err != nil {
		t.Fatal("veto")
	}
	blocked = false
	for _, result := range []string{"duplicate", "conflict"} {
		saved, err = c.persist(gate, func() (string, error) { return result, nil }, scrub)
		if saved != (result == "duplicate") || err != nil {
			t.Fatal(result)
		}
	}
	var calls int
	write := func(at time.Time, counts, dates M) bool {
		calls++
		if counts["queued"] != 1 || counts["dropped"] != 1 || dates["last_seen_at"] != epoch || dates["last_event_at"] != epoch {
			t.Fatal("missing counters", counts, dates)
		}
		return calls == 2
	}
	c.health.flush(false, write)
	c.health.flush(false, write)
	if calls != 1 {
		t.Fatal("failed write bypassed throttle")
	}
	c.health.flush(true, write)
	if calls != 2 || c.health.queued != 0 || c.health.dropped != 0 {
		t.Fatal("counter recovery")
	}
}

func TestTriggerAndAIProducerInputs(t *testing.T) {
	if TriggerRunSource(M{"message_id": "bad id", "id": "123", "redeemed_at": "timestamp"}) != "redemption:123" || TriggerRunSource(M{"id": "123"}) != "" {
		t.Fatal("unverified trigger source")
	}
	if CommandKind(M{"func": "shoutout"}) != "built_in" || CommandKind(M{"func": "custom"}) != "custom" {
		t.Fatal("built-in command mapping")
	}
	if ModerationApplied("timeout", 0) != "ban" || SpamProtectionReason(M{"ads": 0.2, "insults": 0.5}) != "insults" {
		t.Fatal("moderation mapping")
	}
	var a AITally
	a.Add(M{"total_tokens": 12, "cost_details": M{"upstream_inference_prompt_cost": 0.000012}}, true)
	a.Add(M{"total_tokens": 2, "cost_details": M{"upstream_inference_prompt_cost": 0.001}}, false)
	if a.Calls != 2 || a.Tokens != 14 || a.Credits != 2 {
		t.Fatal(a)
	}
}
