package growth

import (
	"strings"
	"testing"
	"time"
)

func TestParseAcquisitionClosedSchema(t *testing.T) {
	visitor := strings.Repeat("b", 32)
	visit := map[string]any{"event": "visit", "visitor": visitor, "source": "referral"}
	got, ok := ParseAcquisition(visit)
	if !ok || got.Event != "visit" || got.Visitor != visitor || got.Source != "referral" {
		t.Fatalf("visit = %+v, %v", got, ok)
	}
	if _, ok := ParseAcquisition(map[string]any{"event": "registration_started", "visitor": visitor}); !ok {
		t.Fatal("registration_started rejected")
	}
	bad := []any{
		nil, []any{}, growthTestSlice{"event", "signup", "visitor", visitor},
		map[string]any{"event": "visit", "visitor": visitor, "source": "https://example.test/"},
		map[string]any{"event": "visit", "visitor": visitor, "source": "direct", "creator_ref": growthTestRef(1)},
		map[string]any{"event": "visit", "visitor": strings.ToUpper(visitor), "source": "direct"},
		map[string]any{"event": "registration_started", "visitor": visitor, "source": "direct"},
	}
	for i, value := range bad {
		if _, ok := ParseAcquisition(value); ok {
			t.Fatalf("bad %d accepted: %#v", i, value)
		}
	}
}

type growthTestSlice []string

func TestBroadcasterAndAccountRole(t *testing.T) {
	user := map[string]any{
		"_id": "owner",
		"accounts": []any{
			map[string]any{"type": "twitch", "id": "1", "account_role": "bot"},
			map[string]any{"type": "twitch", "id": "2"},
			map[string]any{"type": "twitch", "id": "3", "account_role": "broadcaster"},
			map[string]any{"type": "kick", "id": "2", "account_role": "broadcaster"},
			map[string]any{"type": "twitch", "id": "4", "account_role": "owner"},
		},
	}
	if Broadcaster(user, "twitch", "1") != nil || Broadcaster(user, "twitch", "4") != nil {
		t.Fatal("bot/unknown role returned as broadcaster")
	}
	for _, id := range []string{"2", "3"} {
		account := Broadcaster(user, "twitch", id)
		if account == nil || account["id"] != id || account["type"] != "twitch" {
			t.Fatalf("twitch %s account = %#v", id, account)
		}
	}
	if Broadcaster(user, "kick", "2") == nil || Broadcaster(user, "kick", "3") != nil {
		t.Fatal("platform account matching failed")
	}
	query := BroadcasterQuery("twitch", "55")
	accounts, _ := growthTestMap(query["accounts"])
	elem, _ := growthTestMap(accounts["$elemMatch"])
	if elem["type"] != "twitch" || elem["id"] != "55" {
		t.Fatalf("query = %#v", query)
	}
	role, _ := growthTestMap(elem["account_role"])
	if role["$ne"] != "bot" {
		t.Fatalf("query role = %#v", elem)
	}
}

func TestBotStateMirrorsFlags(t *testing.T) {
	cases := []struct {
		account map[string]any
		want    string
	}{
		{nil, "unknown"},
		{map[string]any{"actived": true, "has_permissions": true, "chat_enabled": false}, "enabled"},
		{map[string]any{"actived": false, "has_permissions": false, "chat_enabled": true}, "enabled"},
		{map[string]any{"actived": true, "has_permissions": false, "chat_enabled": false}, "disabled"},
		{map[string]any{"actived": false, "has_permissions": true, "chat_enabled": false}, "disabled"},
		{map[string]any{"actived": true, "has_permissions": true}, "enabled"},
		{map[string]any{"actived": true, "chat_enabled": false}, "unknown"},
		{map[string]any{"actived": false, "has_permissions": false}, "unknown"},
		{map[string]any{"actived": "true", "has_permissions": true, "chat_enabled": false}, "unknown"},
	}
	for i, tc := range cases {
		if got := BotState(tc.account); got != tc.want {
			t.Fatalf("case %d = %q, want %q", i, got, tc.want)
		}
	}
}

func TestStreamObservedEventContract(t *testing.T) {
	ids, _ := NewGrowthIDs(strings.Repeat("fixture-hmac-", 3))
	const now = int64(1_797_268_800_000)
	input := StreamObservedInput{
		Platform: "twitch", Channel: "55", StreamID: "315000000009", Owner: "65f000000000000000000001",
		Plan: "premium", Account: map[string]any{"actived": true, "has_permissions": true, "chat_enabled": true},
		Receipt: "helix/1", ObservedAt: time.UnixMilli(now - 5_000).UTC(), NowMs: now,
	}
	event, err := StreamObservedEvent(ids, input)
	if err != nil || event == nil {
		t.Fatalf("event = %#v, %v", event, err)
	}
	serialized, err := SerializeEvent(event)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	if serialized.Type() != "stream_observed" {
		t.Fatalf("type = %q", serialized.Type())
	}
	if v, _ := serialized.Get("bot_state"); v != "enabled" {
		t.Fatalf("bot_state = %#v", v)
	}
	if v, _ := serialized.Get("plan_at_use"); v != "premium" {
		t.Fatalf("plan_at_use = %#v", v)
	}
	if v, _ := serialized.Get("occurred_at"); v != time.UnixMilli(now-5_000).UTC().Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("occurred_at = %#v", v)
	}
	creatorRef, _ := ids.CreatorRef(input.Owner)
	channelRef, _ := ids.ChannelRef("twitch", input.Channel)
	streamRef, _ := ids.StreamRef("twitch", input.Channel, input.StreamID)
	if v, _ := serialized.Get("creator_ref"); v != creatorRef {
		t.Fatalf("creator_ref = %#v want %s", v, creatorRef)
	}
	if v, _ := serialized.Get("channel_ref"); v != channelRef {
		t.Fatalf("channel_ref = %#v want %s", v, channelRef)
	}
	if v, _ := serialized.Get("stream_ref"); v != streamRef {
		t.Fatalf("stream_ref = %#v want %s", v, streamRef)
	}
	again, _ := StreamObservedEvent(ids, input)
	firstID, _ := serialized.Get("event_id")
	againSer, _ := SerializeEvent(again)
	secondID, _ := againSer.Get("event_id")
	if firstID != secondID {
		t.Fatalf("event id unstable: %v %v", firstID, secondID)
	}
	// Invalid plan is omitted rather than failing.
	noPlan := input
	noPlan.Plan = "bogus"
	if noPlanEvent, err := StreamObservedEvent(ids, noPlan); err != nil || noPlanEvent == nil {
		t.Fatalf("invalid plan event = %#v %v", noPlanEvent, err)
	} else if _, has := noPlanEvent["plan_at_use"]; has {
		t.Fatal("invalid plan included")
	}
	// Stale/future/malformed sightings are dropped.
	stale := input
	stale.ObservedAt = time.UnixMilli(now - StreamObservedMaxAgeMs - 1).UTC()
	if event, err := StreamObservedEvent(ids, stale); event != nil || err != nil {
		t.Fatalf("stale = %#v %v", event, err)
	}
	future := input
	future.ObservedAt = time.UnixMilli(now + StreamObservedMaxSkewMs + 1).UTC()
	if event, _ := StreamObservedEvent(ids, future); event != nil {
		t.Fatal("future sighting accepted")
	}
	tooLong := input
	tooLong.Receipt = strings.Repeat("é", MaxObservedReceiptLength+1)
	if event, _ := StreamObservedEvent(ids, tooLong); event != nil {
		t.Fatal("long receipt accepted")
	}
	multibyte := input
	multibyte.Receipt = strings.Repeat("ñ", MaxObservedReceiptLength)
	if event, err := StreamObservedEvent(ids, multibyte); err != nil || event == nil {
		t.Fatalf("multibyte receipt = %#v %v", event, err)
	}
	for _, bad := range []StreamObservedInput{
		{Platform: "youtube", Channel: "1", StreamID: "2", Owner: "3", Receipt: "r", ObservedAt: input.ObservedAt, NowMs: now},
		{Platform: "twitch", Channel: "", StreamID: "2", Owner: "3", Receipt: "r", ObservedAt: input.ObservedAt, NowMs: now},
		{Platform: "twitch", Channel: "1", StreamID: "", Owner: "3", Receipt: "r", ObservedAt: input.ObservedAt, NowMs: now},
		{Platform: "twitch", Channel: "1", StreamID: "2", Owner: "", Receipt: "r", ObservedAt: input.ObservedAt, NowMs: now},
		{Platform: "twitch", Channel: "1", StreamID: "2", Owner: "3", Receipt: "", ObservedAt: input.ObservedAt, NowMs: now},
	} {
		if event, _ := StreamObservedEvent(ids, bad); event != nil {
			t.Fatalf("malformed input accepted: %#v", bad)
		}
	}
}

func TestObservationThrottleAndSessionCovers(t *testing.T) {
	throttle := NewObservationThrottle(StreamObservedRepeatMs, 2)
	const at = int64(1_000_000)
	if !throttle.Claim("a", at, "state") {
		t.Fatal("first claim rejected")
	}
	if throttle.Claim("a", at+1_000, "state") {
		t.Fatal("repeat claim accepted")
	}
	if !throttle.Claim("a", at+1_000, "other") {
		t.Fatal("state change rejected")
	}
	repeatAt := at + 1_000 + StreamObservedRepeatMs - streamObservedJitterMs
	if !throttle.Claim("a", repeatAt, "other") {
		t.Fatal("repeat after interval rejected")
	}
	throttle.Release("a", repeatAt-1) // not matching latest at
	if throttle.Size() != 1 {
		t.Fatalf("size = %d", throttle.Size())
	}
	throttle.Release("a", repeatAt)
	if throttle.Size() != 0 {
		t.Fatalf("size after release = %d", throttle.Size())
	}
	if !throttle.Claim("b", 10, "s") || !throttle.Claim("c", 11, "s") {
		t.Fatal("bounded claims failed")
	}
	if !throttle.Claim("d", 12, "s") {
		t.Fatal("eviction claim failed")
	}
	if throttle.Size() != 2 {
		t.Fatalf("bounded size = %d", throttle.Size())
	}

	base := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	if !SessionCovers(map[string]any{"status": "live", "ended_at": nil, "last_seen_live_at": base.Add(-time.Minute)}, base) {
		t.Fatal("recent live session not covered")
	}
	if SessionCovers(map[string]any{"status": "live", "ended_at": nil, "last_seen_live_at": base.Add(-21 * time.Minute)}, base) {
		t.Fatal("stale live session covered")
	}
	if !SessionCovers(map[string]any{"status": "orphaned", "closure_source": "snapshot", "last_seen_live_at": base}, base) {
		t.Fatal("snapshot orphan at last seen not covered")
	}
	if SessionCovers(map[string]any{"status": "orphaned", "closure_source": "snapshot", "last_seen_live_at": base.Add(-time.Second)}, base) {
		t.Fatal("snapshot orphan past last seen covered")
	}
	if !SessionCovers(map[string]any{"status": "offline", "ended_at": base.Add(-time.Hour), "last_seen_live_at": base.Add(-time.Hour)}, base) {
		t.Fatal("eventsub closed session not covered")
	}
	if !SessionCovers(map[string]any{"status": "live"}, base) {
		t.Fatal("unknown sighting session not covered")
	}
}

func TestProducerHelperContracts(t *testing.T) {
	receipt, ok := GrowthReceipt("id", 123)
	if !ok || receipt != "id/123" {
		t.Fatalf("receipt = %q %v", receipt, ok)
	}
	if _, ok := GrowthReceipt("", "x"); ok {
		t.Fatal("empty part accepted")
	}
	if _, ok := GrowthReceipt(" x"); ok {
		t.Fatal("outer space accepted")
	}
	if _, ok := GrowthReceipt("a\nb"); ok {
		t.Fatal("control accepted")
	}
	if _, ok := GrowthReceipt(strings.Repeat("é", 401)); ok {
		t.Fatal("long receipt accepted")
	}
	if r, ok := GrowthReceipt(strings.Repeat("é", 400)); !ok || r != strings.Repeat("é", 400) {
		t.Fatal("400-rune UTF-8 receipt rejected")
	}
	if CommandKind(map[string]any{"reserved": true}) != "built_in" ||
		CommandKind(map[string]any{"func": "vip"}) != "built_in" ||
		CommandKind(map[string]any{"func": "custom"}) != "custom" {
		t.Fatal("command kind mismatch")
	}
	if ModerationApplied("delete", nil) != "message_deleted" ||
		ModerationApplied("timeout", 10) != "timeout" ||
		ModerationApplied("timeout", 0) != "ban" ||
		ModerationApplied("ban", nil) != "ban" ||
		ModerationApplied("none", nil) != "" {
		t.Fatal("moderation applied mismatch")
	}
	if SpamProtectionReason(map[string]any{"spam": 0.1, "ads": 0.7, "profanity": 0.2}) != "ads" {
		t.Fatal("spam reason mismatch")
	}
	if SpamProtectionReason(nil) != "spam" || ModerationRuleReason("emote_spam") != "spam" || ModerationRuleReason("caps") != "rule" {
		t.Fatal("rule reason mismatch")
	}
	if LLMCreditsForCost(0) != 0 || LLMCreditsForCost(0.00041) != 41 {
		t.Fatalf("llm credits = %d", LLMCreditsForCost(0.00041))
	}
	started := time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC)
	ended := started.Add(90 * time.Second)
	milestone := StreamEndedMilestone(map[string]any{"stream_id": "315000000009", "started_at": started}, ended, ended.UnixMilli())
	if milestone == nil || milestone.Type != "stream_ended" || milestone.StreamSeconds != 90 {
		t.Fatalf("stream ended milestone = %#v", milestone)
	}
	if StreamEndedMilestone(map[string]any{"stream_id": "stream-fallback", "started_at": started}, ended, ended.UnixMilli()) != nil {
		t.Fatal("fallback stream id accepted")
	}
	envelope := OnlineEnvelope{
		EventKey: "evt-key", Source: "twitch-eventsub", Type: "stream.started", StreamID: "315000000009",
		JournaledAt: time.UnixMilli(1_797_268_800_000).UTC(),
	}
	obs, ok := OnlineObservationFromEvent(envelope, 1_797_268_800_000)
	if !ok || obs.StreamID != "315000000009" || obs.Receipt != "online/evt-key" {
		t.Fatalf("online observation = %#v %v", obs, ok)
	}
	envelope.StaleRetry = true
	if _, ok := OnlineObservationFromEvent(envelope, 1_797_268_800_000); ok {
		t.Fatal("stale retry accepted")
	}
}
