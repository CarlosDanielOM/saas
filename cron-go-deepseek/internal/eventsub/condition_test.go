package eventsub

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestBuildExpectedConditionsPreserveBotIdentities(t *testing.T) {
	chat := SubscriptionType{Type: "channel.chat.message", Condition: map[string]any{"broadcaster_user_id": "template", "user_id": BotAccountID}}
	follow := SubscriptionType{Type: "channel.follow", Condition: map[string]any{"broadcaster_user_id": "template", "moderator_user_id": BotAccountID}}
	raid := SubscriptionType{Type: "channel.raid", Condition: map[string]any{"to_broadcaster_user_id": "template"}}
	userUpdate := SubscriptionType{Type: "user.update", Condition: map[string]any{"user_id": "template"}}

	if got := BuildExpectedEventsubCondition(chat, "channel-1"); !reflect.DeepEqual(got, map[string]any{
		"broadcaster_user_id": "channel-1",
		"user_id":             BotAccountID,
	}) {
		t.Fatalf("chat condition = %#v", got)
	}
	if got := BuildExpectedEventsubCondition(follow, "channel-1"); !reflect.DeepEqual(got, map[string]any{
		"broadcaster_user_id": "channel-1",
		"moderator_user_id":   BotAccountID,
	}) {
		t.Fatalf("follow condition = %#v", got)
	}
	if got := BuildExpectedEventsubCondition(raid, "channel-1"); !reflect.DeepEqual(got, map[string]any{
		"to_broadcaster_user_id": "channel-1",
	}) {
		t.Fatalf("incoming raid condition = %#v", got)
	}
	if got := BuildExpectedEventsubCondition(userUpdate, "channel-1"); !reflect.DeepEqual(got, map[string]any{
		"user_id": "channel-1",
	}) {
		t.Fatalf("user.update condition = %#v", got)
	}
}

func TestRaidDirectionAndOutgoingCondition(t *testing.T) {
	outgoing := SubscriptionType{Type: "channel.raid", Condition: map[string]any{"from_broadcaster_user_id": "old"}}
	got := BuildExpectedEventsubCondition(outgoing, "channel-2")
	if !reflect.DeepEqual(got, map[string]any{"from_broadcaster_user_id": "channel-2"}) {
		t.Fatalf("outgoing condition = %#v", got)
	}
	if RaidDirectionOf(got) != RaidOutgoing {
		t.Fatalf("direction = %q, want outgoing", RaidDirectionOf(got))
	}
	if RaidDirectionOf(map[string]any{"to_broadcaster_user_id": "channel-2", "from_broadcaster_user_id": ""}) != RaidIncoming {
		t.Fatal("empty from field must be incoming")
	}
	if RaidConfigType("channel.raid", got) != OutgoingRaidEvent {
		t.Fatal("outgoing raid type not mapped")
	}
	if !IsRaidEvent("channel.raid") || !IsRaidEvent(OutgoingRaidEvent) || IsRaidEvent("channel.follow") {
		t.Fatal("IsRaidEvent mismatch")
	}
	if !reflect.DeepEqual(RaidCondition("c", RaidOutgoing), map[string]any{"from_broadcaster_user_id": "c"}) {
		t.Fatal("RaidCondition outgoing mismatch")
	}
	if !reflect.DeepEqual(RaidCondition("c", RaidIncoming), map[string]any{"to_broadcaster_user_id": "c"}) {
		t.Fatal("RaidCondition incoming mismatch")
	}
}

func TestStableConditionFiltersEmptyAndPreservesMultibyte(t *testing.T) {
	condition := map[string]any{
		"user_id":                  "mod-😀",
		"broadcaster_user_id":      "canal-ñandú-漢字",
		"to_broadcaster_user_id":   "",
		"from_broadcaster_user_id": nil,
	}
	got := StableCondition(condition)
	want := `{"broadcaster_user_id":"canal-ñandú-漢字","user_id":"mod-😀"}`
	if got != want {
		t.Fatalf("StableCondition = %q, want %q", got, want)
	}
	if !utf8.ValidString(got) {
		t.Fatal("condition output is not valid UTF-8")
	}
	if SubscriptionKey("channel.chat.message", "1", condition) != "channel.chat.message:1:"+want {
		t.Fatalf("SubscriptionKey = %q", SubscriptionKey("channel.chat.message", "1", condition))
	}
	// Reordered maps with the same populated entries produce the same key.
	reordered := map[string]any{"user_id": "mod-😀", "broadcaster_user_id": "canal-ñandú-漢字"}
	if SubscriptionKey("channel.chat.message", "1", reordered) != SubscriptionKey("channel.chat.message", "1", condition) {
		t.Fatal("condition key depends on map insertion order")
	}
}

func TestShouldTripEventsubCircuitBreaker(t *testing.T) {
	ratio := 0.25
	minCount := 5
	if !ShouldTripEventsubCircuitBreaker(20, 6, &ratio, &minCount) {
		t.Fatal("6/20 unhealthy should trip")
	}
	if ShouldTripEventsubCircuitBreaker(20, 4, &ratio, &minCount) {
		t.Fatal("4/20 unhealthy should not trip")
	}
	if ShouldTripEventsubCircuitBreaker(100, 10, &ratio, &minCount) {
		t.Fatal("10/100 unhealthy should not trip")
	}
	if ShouldTripEventsubCircuitBreaker(0, 0, &ratio, &minCount) {
		t.Fatal("zero managed should not trip")
	}
	if !ShouldTripEventsubCircuitBreaker(5, 5, &ratio, &minCount) {
		t.Fatal("all unhealthy should trip")
	}
	zero := 0.0
	one := 1
	if ShouldTripEventsubCircuitBreaker(5, 5, &zero, &one) != true {
		t.Fatal("ratio 0 min 1 should trip")
	}
	high := 1.0
	if ShouldTripEventsubCircuitBreaker(5, 5, &high, &minCount) {
		t.Fatal("ratio 1 uses strict greater-than and must not trip")
	}
	nan := math.NaN()
	if ShouldTripEventsubCircuitBreaker(5, 5, &nan, &minCount) {
		t.Fatal("NaN ratio must not trip")
	}
	if !ShouldTripEventsubCircuitBreaker(5, 5, nil, nil) {
		t.Fatal("nil ratio/minCount should use defaults 0.25/5")
	}
}

func TestRemoteIsHealthyPendingGrace(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	created := now.Add(-29 * time.Minute).Format(time.RFC3339)
	pending := RemoteSubscription{Status: "webhook_callback_verification_pending", CreatedAt: created}
	if !RemoteIsHealthy(now, pending) {
		t.Fatal("recent pending verification should be healthy")
	}
	expired := RemoteSubscription{Status: "webhook_callback_verification_pending", CreatedAt: now.Add(-31 * time.Minute).Format(time.RFC3339)}
	if RemoteIsHealthy(now, expired) {
		t.Fatal("old pending verification should be unhealthy")
	}
	if RemoteIsHealthy(now, RemoteSubscription{Status: "webhook_callback_verification_pending", CreatedAt: "not-a-date"}) {
		t.Fatal("invalid timestamp should be unhealthy")
	}
	if !RemoteIsHealthy(now, RemoteSubscription{Status: "enabled", CreatedAt: "not-a-date"}) {
		t.Fatal("enabled should be healthy regardless of timestamp")
	}
	if RemoteIsHealthy(now, RemoteSubscription{Status: "authorization_revoked"}) {
		t.Fatal("revoked should be unhealthy")
	}
}

func TestSubscriptionRegistryExactTopicsAndConfigs(t *testing.T) {
	if len(SubscriptionTypes) != 30 {
		t.Fatalf("subscription count = %d, want 30", len(SubscriptionTypes))
	}
	if SubscriptionTypes[0].Type != "channel.chat.message" || SubscriptionTypes[29].Type != "automod.message.hold" {
		t.Fatalf("registry bounds = %q .. %q", SubscriptionTypes[0].Type, SubscriptionTypes[29].Type)
	}
	byKey := map[string]SubscriptionType{}
	for _, item := range SubscriptionTypes {
		byKey[item.Type+"@"+item.Version] = item
	}
	if got := byKey["channel.chat.notification@1"].Config["message"]; got != "$(user) has a streak of $(twitch.streak) days!" {
		t.Fatalf("chat notification message = %#v", got)
	}
	if got := byKey["channel.follow@2"]; got.Condition["moderator_user_id"] != BotAccountID || got.Config["message"] != "$(user) has followed, Welcome to the stream!" {
		t.Fatalf("follow subscription = %#v", got)
	}
	raids := []SubscriptionType{}
	for _, item := range SubscriptionTypes {
		if item.Type == "channel.raid" {
			raids = append(raids, item)
		}
	}
	if len(raids) != 2 || raids[0].AutoSubscribe != true || raids[1].AutoSubscribe != false {
		t.Fatalf("raid subscriptions = %#v", raids)
	}
	if raids[1].Config["minViewers"] != int32(0) || raids[1].Config["clipEnabled"] != false || raids[1].Config["message"] != "" {
		t.Fatalf("outgoing raid config = %#v", raids[1].Config)
	}
	for _, typ := range []string{"channel.poll.begin", "channel.poll.progress", "channel.poll.end",
		"channel.prediction.begin", "channel.prediction.progress", "channel.prediction.lock", "channel.prediction.end",
		"channel.goal.begin", "channel.goal.progress", "channel.goal.end"} {
		if _, ok := byKey[typ+"@1"]; !ok {
			t.Fatalf("missing subscription %s", typ)
		}
	}
	if byKey["channel.hype_train.begin@2"].Config["message"] != "Hype train has started! It started at $(hypetrain.progress) and will end at $(hypetrain.end)" {
		t.Fatal("hype train begin message mismatch")
	}
	if byKey[CanonicalBitsEventType+"@1"].Config["message"] != "$(user) cheered $(cheer.amount) bits!" {
		t.Fatal("bits message mismatch")
	}
}

func TestLegacyBitsHelpers(t *testing.T) {
	if !IsLegacyBitsEventType("channel.cheer") || !IsLegacyBitsEventType("channel.bit.use") || IsLegacyBitsEventType("channel.bits.use") {
		t.Fatal("IsLegacyBitsEventType mismatch")
	}
	if !IsBitsEventType(CanonicalBitsEventType) || !IsBitsEventType("channel.cheer") || IsBitsEventType("channel.follow") {
		t.Fatal("IsBitsEventType mismatch")
	}
	if CanonicalizeEventsubType("channel.cheer") != CanonicalBitsEventType || CanonicalizeEventsubType("channel.follow") != "channel.follow" {
		t.Fatal("CanonicalizeEventsubType mismatch")
	}
	want := []string{CanonicalBitsEventType, "channel.cheer", "channel.bit.use"}
	if got := GetEquivalentEventsubTypes("channel.cheer"); !reflect.DeepEqual(got, want) {
		t.Fatalf("GetEquivalentEventsubTypes = %#v", got)
	}
	if got := GetEquivalentEventsubTypes("channel.follow"); !reflect.DeepEqual(got, []string{"channel.follow"}) {
		t.Fatalf("GetEquivalentEventsubTypes(non-bits) = %#v", got)
	}
}

func TestResolveRemoteChannelIDPrecedence(t *testing.T) {
	remote := RemoteSubscription{Condition: map[string]any{
		"broadcaster_user_id":      "",
		"to_broadcaster_user_id":   "to-1",
		"from_broadcaster_user_id": "from-1",
		"user_id":                  "user-1",
	}}
	if got := ResolveRemoteChannelID(remote); got != "to-1" {
		t.Fatalf("ResolveRemoteChannelID = %q", got)
	}
	if got := ResolveRemoteChannelID(RemoteSubscription{Condition: map[string]any{"user_id": "user-😀"}}); got != "user-😀" || !utf8.ValidString(got) {
		t.Fatalf("multibyte remote channel = %q", got)
	}
	if got := ResolveRemoteChannelID(RemoteSubscription{}); got != "" {
		t.Fatalf("nil condition = %q", got)
	}
}

func TestConditionStringAndEmptyHelpers(t *testing.T) {
	condition := map[string]any{"from_broadcaster_user_id": "café-😀"}
	if conditionString(condition, "from_broadcaster_user_id") != "café-😀" {
		t.Fatal("conditionString mismatch")
	}
	if conditionString(condition, "missing") != "" {
		t.Fatal("missing condition field must be empty")
	}
	if !conditionIsEmpty(map[string]any{"x": ""}) || conditionIsEmpty(condition) {
		t.Fatal("conditionIsEmpty mismatch")
	}
	if strings.Join(sortedKeys(condition), ",") != "from_broadcaster_user_id" {
		t.Fatal("sortedKeys mismatch")
	}
}
