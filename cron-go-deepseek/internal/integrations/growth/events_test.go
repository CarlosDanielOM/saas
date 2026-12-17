package growth

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func growthTestRef(n int) string {
	return strings.Repeat("0", 64-len(fmt.Sprintf("%x", n))) + fmt.Sprintf("%x", n)
}

func growthTestEventID() string { return strings.Repeat("a", 32) }

func growthTestModuleUsed(over map[string]any) Event {
	e := Event{
		"type": "module_used", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00Z",
		"platform": "twitch", "channel_ref": growthTestRef(1), "scope": "authorized", "module": "commands",
	}
	for k, v := range over {
		e[k] = v
	}
	return e
}

func growthTestValidationField(t *testing.T, err error) string {
	t.Helper()
	var v *GrowthValidationError
	if !errors.As(err, &v) {
		t.Fatalf("error %v is not GrowthValidationError", err)
	}
	return v.Field
}

func TestSerializeEventFixedOrderAndWireValues(t *testing.T) {
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	visit := Event{
		"type": "visit", "event_id": growthTestEventID(), "occurred_at": at,
		"anon_ref": growthTestRef(2), "source": "docs", "campaign": "navidad-2026",
	}
	serialized, err := SerializeEvent(visit)
	if err != nil {
		t.Fatalf("SerializeEvent: %v", err)
	}
	body, err := serialized.Body()
	if err != nil {
		t.Fatalf("Body: %v", err)
	}
	want := `{"event_id":"` + growthTestEventID() + `","occurred_at":"2026-12-13T10:00:00.000Z","type":"visit","anon_ref":"` + growthTestRef(2) + `","source":"docs","campaign":"navidad-2026"}`
	if body != want {
		t.Fatalf("body = %s\nwant %s", body, want)
	}
	link, err := SerializeEvent(Event{
		"type": "link", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00+02:00",
		"anon_ref": growthTestRef(2), "creator_ref": growthTestRef(3),
	})
	if err != nil {
		t.Fatalf("SerializeEvent link: %v", err)
	}
	linkBody, _ := link.Body()
	if strings.Index(linkBody, `"anon_ref"`) > strings.Index(linkBody, `"creator_ref"`) {
		t.Fatalf("link field order: %s", linkBody)
	}
	if !strings.Contains(linkBody, `"occurred_at":"2026-12-13T10:00:00+02:00"`) {
		t.Fatalf("string timestamp must be preserved: %s", linkBody)
	}
	ser, err := SerializeEvent(growthTestModuleUsed(map[string]any{"count": 3, "stream_ref": growthTestRef(4)}))
	if err != nil {
		t.Fatalf("module used: %v", err)
	}
	if v, ok := ser.Get("count"); !ok || v.(int64) != 3 {
		t.Fatalf("count = %#v", v)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal([]byte(growthTestBody(t, ser)), &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded["count"].(float64) != 3 {
		t.Fatalf("decoded count = %#v", decoded["count"])
	}
}

func growthTestBody(t *testing.T, e SerializedEvent) string {
	t.Helper()
	body, err := e.Body()
	if err != nil {
		t.Fatalf("Body: %v", err)
	}
	return body
}

func TestSerializeEventRejectsUnknownFieldsAndBadValues(t *testing.T) {
	bad := []map[string]any{
		{"metadata": map[string]any{"x": 1}},
		{"username": "someone"},
		{"count": 0},
		{"count": 1.5},
		{"count": "2"},
		{"count": 1_000_001},
		{"channel_ref": strings.ToUpper(growthTestRef(10))},
		{"platform": "youtube"},
		{"scope": "x"},
		{"module": "nope"},
		{"event_id": strings.Repeat("A", 32)},
		{"occurred_at": "13/12/2026"},
		{"stream_seconds": 10},
	}
	for i, over := range bad {
		_, err := SerializeEvent(growthTestModuleUsed(over))
		if err == nil {
			t.Fatalf("case %d accepted: %#v", i, over)
		}
		var v *GrowthValidationError
		if !errors.As(err, &v) {
			t.Fatalf("case %d wrong error %T", i, err)
		}
		if strings.Contains(err.Error(), "someone") || strings.Contains(err.Error(), "youtube") {
			t.Fatalf("error echoed value: %v", err)
		}
	}
	if _, err := SerializeEvent(Event{"type": "signup", "event_id": growthTestEventID(), "occurred_at": "x"}); err == nil {
		t.Fatal("missing occurred_at accepted")
	}
	if _, err := SerializeEvent(Event{"type": "signup", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00Z"}); growthTestValidationField(t, err) != "creator_ref" {
		t.Fatalf("missing creator ref error = %v", err)
	}
}

func TestSerializeEventModuleSpecificFieldsAndModerationTuple(t *testing.T) {
	if _, err := SerializeEvent(growthTestModuleUsed(map[string]any{"tts_characters": 5})); err == nil || !strings.Contains(err.Error(), "only allowed for module tts") {
		t.Fatalf("tts field on commands error = %v", err)
	}
	tts, err := SerializeEvent(growthTestModuleUsed(map[string]any{
		"module": "tts", "tts_characters": 7, "voice_tier": "ai",
		"input_origin": "twitch", "measured_by": "provider", "credits_spent": 5,
	}))
	if err != nil {
		t.Fatalf("tts serialize: %v", err)
	}
	if v, _ := tts.Get("tts_characters"); v.(int64) != 7 {
		t.Fatalf("tts characters = %#v", v)
	}
	for _, over := range []map[string]any{
		{"module": "tts", "input_origin": "kick"},
		{"module": "tts", "measured_by": "cdom"},
		{"module": "commands", "credits_spent": 1},
		{"module": "commands", "purpose": "same_product_offers"},
		{"module": "tts", "tts_characters": 0},
	} {
		if _, err := SerializeEvent(growthTestModuleUsed(over)); err == nil {
			t.Fatalf("invalid module event accepted: %#v", over)
		}
	}
	overlays, err := SerializeEvent(growthTestModuleUsed(map[string]any{"module": "overlays", "overlay_seconds": 86_400}))
	if err != nil {
		t.Fatalf("overlay max: %v", err)
	}
	if v, _ := overlays.Get("overlay_seconds"); v.(int64) != 86_400 {
		t.Fatalf("overlay seconds = %#v", v)
	}
	if _, err := SerializeEvent(growthTestModuleUsed(map[string]any{"module": "overlays", "overlay_seconds": 86_401})); err == nil {
		t.Fatal("overlay over max accepted")
	}
	tuple := map[string]any{"module": "moderation", "action": "timeout", "reason": "spam", "initiator": "automatic", "outcome": "applied"}
	if _, err := SerializeEvent(growthTestModuleUsed(tuple)); err != nil {
		t.Fatalf("moderation tuple: %v", err)
	}
	if _, err := SerializeEvent(growthTestModuleUsed(map[string]any{"module": "moderation", "action": "timeout", "reason": "spam", "initiator": "automatic"})); err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("incomplete tuple error = %v", err)
	}
	if _, err := SerializeEvent(growthTestModuleUsed(map[string]any{
		"module": "moderation", "action": "ban", "reason": "spam", "initiator": "automatic", "outcome": "applied", "count": 2,
	})); err == nil || !strings.Contains(err.Error(), "count: must be 1") {
		t.Fatalf("moderation count error = %v", err)
	}
	if _, err := SerializeEvent(growthTestModuleUsed(map[string]any{
		"module": "moderation", "action": "ban", "reason": "spam", "initiator": "automatic", "outcome": "already_banned",
	})); err == nil {
		t.Fatal("unapplied moderation outcome accepted")
	}
}

func TestSerializeEventCampaignAndStreamEndedAndObserved(t *testing.T) {
	validCampaigns := []string{"navidad-2026", "ñandú", "a_b", "a\u0301"}
	for _, campaign := range validCampaigns {
		ev := Event{
			"type": "visit", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00Z",
			"anon_ref": growthTestRef(2), "source": "docs", "campaign": campaign,
		}
		if _, err := SerializeEvent(ev); err != nil {
			t.Fatalf("campaign %q rejected: %v", campaign, err)
		}
	}
	invalidCampaigns := []string{"Navidad", "a b", "-a", "a--b", "a_", strings.Repeat("a", 65), "a\u0301\u0301\u0301\u0301", "😀", "x\uFE0F"}
	for _, campaign := range invalidCampaigns {
		ev := Event{
			"type": "visit", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00Z",
			"anon_ref": growthTestRef(2), "source": "docs", "campaign": campaign,
		}
		if _, err := SerializeEvent(ev); err == nil {
			t.Fatalf("campaign %q accepted", campaign)
		}
	}
	streamEnded := Event{
		"type": "stream_ended", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00Z",
		"platform": "kick", "channel_ref": growthTestRef(1), "stream_ref": growthTestRef(2), "scope": "ecosystem",
		"creator_ref": growthTestRef(3), "stream_seconds": 3600,
	}
	if _, err := SerializeEvent(streamEnded); err != nil {
		t.Fatalf("stream ended: %v", err)
	}
	streamEnded["stream_seconds"] = 604_801
	if _, err := SerializeEvent(streamEnded); err == nil {
		t.Fatal("stream_seconds over max accepted")
	}
	streamEnded["stream_seconds"] = 10
	delete(streamEnded, "stream_ref")
	if _, err := SerializeEvent(streamEnded); err == nil || growthTestValidationField(t, err) != "stream_ref" {
		t.Fatalf("missing stream_ref error = %v", err)
	}
	observed := Event{
		"type": "stream_observed", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00Z",
		"platform": "twitch", "creator_ref": growthTestRef(1), "channel_ref": growthTestRef(2), "stream_ref": growthTestRef(3),
		"bot_state": "enabled", "plan_at_use": "premium",
	}
	ser, err := SerializeEvent(observed)
	if err != nil {
		t.Fatalf("stream_observed: %v", err)
	}
	if ser.Type() != "stream_observed" {
		t.Fatalf("type = %q", ser.Type())
	}
	if _, ok := ser.CreatorRef(); !ok {
		t.Fatal("creator ref missing")
	}
}
