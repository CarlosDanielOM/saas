package domain

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func baseGenericEnvelope() Envelope {
	at := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	return Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      "test:receipt:test.event",
		Source:        "test",
		SourceEventID: "receipt",
		Type:          "test.event",
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "channel-1",
		OccurredAt:    at,
		JournaledAt:   at.Add(time.Second),
		ExpiresAt:     at.Add(90 * 24 * time.Hour),
		Payload:       bson.M{"value": "ñandú 😀 日本語"},
		Metadata:      bson.M{"note": "多字节"},
	}
}

func validTwitchEnvelope() Envelope {
	envelope := baseGenericEnvelope()
	key, _ := BuildDomainEventKey("twitch-eventsub", "receipt-1", "channel.follow.received")
	envelope.EventKey = key
	envelope.Source = "twitch-eventsub"
	envelope.SourceEventID = "receipt-1"
	envelope.Type = "channel.follow.received"
	envelope.Subject = &Subject{Provider: "twitch", Kind: "streaming-account", ID: "channel-1"}
	envelope.Payload = bson.M{
		"subscription": bson.M{"type": "channel.follow", "version": "2"},
		"event":        bson.M{"broadcaster_user_id": "channel-1", "user_id": "follower-1"},
	}
	envelope.Metadata = bson.M{"originalEventType": "channel.follow"}
	return envelope
}

func validPolarEnvelope() Envelope {
	envelope := baseGenericEnvelope()
	envelope.Source = "polar-webhook"
	envelope.Type = "billing.order.paid"
	envelope.Topic = TopicDomain
	envelope.ChannelID = ""
	envelope.Subject = &Subject{Provider: "polar", Kind: "customer", ID: "customer-1"}
	envelope.Payload = bson.M{
		"customerId": "customer-1",
		"orderId":    "order-1",
		"status":     "paid",
		"paid":       true,
	}
	envelope.Metadata = bson.M{"originalEventType": "order.paid"}
	return envelope
}

func requireContractError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected contract error, got nil")
	}
	var contract *ContractError
	if !errors.As(err, &contract) {
		t.Fatalf("expected *ContractError, got %T: %v", err, err)
	}
}

func TestValidateDomainEventContractTwitchPolarAndGoals(t *testing.T) {
	twitch := validTwitchEnvelope()
	if err := ValidateDomainEventContract(twitch, ContractModeRetained); err != nil {
		t.Fatalf("valid Twitch retained envelope rejected: %v", err)
	}
	if err := ValidateDomainEventContract(twitch, ContractModeIngest); err != nil {
		t.Fatalf("valid Twitch ingest envelope rejected: %v", err)
	}
	payload, err := GetTwitchPayload(twitch)
	if err != nil || payload["event"] == nil {
		t.Fatalf("GetTwitchPayload = %v, %v", payload, err)
	}

	polar := validPolarEnvelope()
	if err := ValidateDomainEventContract(polar, ContractModeIngest); err != nil {
		t.Fatalf("valid Polar envelope rejected: %v", err)
	}
	if _, err := GetPolarBillingPayload(polar); err != nil {
		t.Fatalf("GetPolarBillingPayload error: %v", err)
	}

	goals := Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      "goals-custom:receipt:goal.item.added",
		Source:        "goals-custom",
		SourceEventID: "receipt",
		Type:          "goal.item.added",
		Topic:         TopicDomain,
		SchemaVersion: 1,
		ChannelID:     "123",
		Subject:       &Subject{Provider: "goals-custom", Kind: "streaming-account", ID: "123"},
		OccurredAt:    time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC),
		JournaledAt:   time.Date(2026, 9, 5, 12, 0, 1, 0, time.UTC),
		ExpiresAt:     time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
		Payload:       bson.M{"itemKey": "sticker", "quantity": int64(3)},
		Metadata:      bson.M{},
	}
	if err := ValidateDomainEventContract(goals, ContractModeIngest); err != nil {
		t.Fatalf("valid goals-custom envelope rejected: %v", err)
	}
	goals.Payload = bson.M{"itemKey": "sticker", "quantity": int64(0)}
	requireContractError(t, ValidateDomainEventContract(goals, ContractModeIngest))
	goals.Payload = bson.M{"itemKey": "Bad-Key", "quantity": int64(1)}
	requireContractError(t, ValidateDomainEventContract(goals, ContractModeIngest))
}

func TestValidateDomainEventContractRetainedLegacyTwitchRow(t *testing.T) {
	timestamp := "2026-09-05T12:00:00.000Z"
	at, _ := time.Parse(time.RFC3339Nano, timestamp)
	legacy := Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      "twitch-eventsub:legacy-receipt:channel.follow.received",
		Source:        "twitch-eventsub",
		SourceEventID: "legacy-receipt",
		Type:          "channel.follow.received",
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "channel-1",
		OccurredAt:    at,
		JournaledAt:   at,
		ExpiresAt:     at.Add(90 * 24 * time.Hour),
		Payload: bson.M{
			"subscription": bson.M{"type": "channel.follow", "id": "sub-1", "version": "2"},
			"event":        bson.M{"broadcaster_user_id": "channel-1", "user_id": "follower-1"},
		},
		Metadata: bson.M{
			"originalEventType":   "channel.follow",
			"subscriptionID":      "sub-1",
			"subscriptionVersion": "2",
			"messageTimestamp":    timestamp,
		},
	}
	if err := ValidateDomainEventContract(legacy, ContractModeRetained); err != nil {
		t.Fatalf("legacy retained row rejected: %v", err)
	}
	requireContractError(t, ValidateDomainEventContract(legacy, ContractModeIngest))
	legacy.Metadata["durableChatHandled"] = true
	requireContractError(t, ValidateDomainEventContract(legacy, ContractModeRetained))
}

func TestValidateDomainEventContractRejectsMalformedTwitchAndPolar(t *testing.T) {
	twitch := validTwitchEnvelope()
	badType := twitch
	badType.Type = "channel.bits.received"
	requireContractError(t, ValidateDomainEventContract(badType, ContractModeRetained))

	badSubject := twitch
	badSubject.Subject = &Subject{Provider: "twitch", Kind: "streaming-account", ID: "other"}
	requireContractError(t, ValidateDomainEventContract(badSubject, ContractModeRetained))

	badVersion := twitch
	badVersion.SchemaVersion = 2
	requireContractError(t, ValidateDomainEventContract(badVersion, ContractModeRetained))

	badEvent := twitch
	badEvent.Payload = bson.M{
		"subscription": bson.M{"type": "channel.follow", "version": "2"},
		"event":        bson.M{"broadcaster_user_id": "channel-1", "user_id": float64(1)},
	}
	requireContractError(t, ValidateDomainEventContract(badEvent, ContractModeRetained))
	badEvent.Payload = bson.M{
		"subscription": bson.M{"type": "channel.follow", "version": "2"},
		"event":        bson.M{"broadcaster_user_id": "channel-1", "user_id": "follower-1", "followed_at": "2026-02-30T12:00:00Z"},
	}
	requireContractError(t, ValidateDomainEventContract(badEvent, ContractModeRetained))

	polar := validPolarEnvelope()
	badPolar := polar
	badPolar.Payload = bson.M{"customerId": "customer-1", "orderId": "order-1", "status": "paid", "paid": false}
	requireContractError(t, ValidateDomainEventContract(badPolar, ContractModeRetained))
	badPolar = polar
	badPolar.Payload = bson.M{"customerId": "customer-1", "orderId": "order-1", "status": "paid", "paid": true, "totalAmount": int64(-1)}
	requireContractError(t, ValidateDomainEventContract(badPolar, ContractModeRetained))
	badPolar = polar
	badPolar.Metadata = bson.M{"originalEventType": "order.paid", "unmapped": true}
	requireContractError(t, ValidateDomainEventContract(badPolar, ContractModeRetained))

	unmapped := polar
	unmapped.Type = "provider.polar.product.created"
	unmapped.Subject = &Subject{Provider: "polar", Kind: "resource", ID: "product-1"}
	unmapped.Payload = bson.M{"providerData": bson.M{"id": "product-1"}}
	unmapped.Metadata = bson.M{"originalEventType": "product.created", "unmapped": true}
	if err := ValidateDomainEventContract(unmapped, ContractModeRetained); err != nil {
		t.Fatalf("valid unmapped Polar envelope rejected: %v", err)
	}
	unmapped.Metadata = bson.M{"originalEventType": "product.created"}
	requireContractError(t, ValidateDomainEventContract(unmapped, ContractModeRetained))
}

func TestValidateDomainEventContractJSONBoundsUnsafeValuesAndUTF8(t *testing.T) {
	base := baseGenericEnvelope()

	cycle := bson.M{}
	cycle["self"] = cycle
	cyclic := base
	cyclic.Payload = bson.M{"cycle": cycle}
	requireContractError(t, ValidateDomainEventContract(cyclic, ContractModeRetained))

	deep := bson.M{"value": "end"}
	for i := 0; i < 35; i++ {
		deep = bson.M{"nested": deep}
	}
	nested := base
	nested.Payload = deep
	requireContractError(t, ValidateDomainEventContract(nested, ContractModeRetained))

	unsafeKey := base
	unsafeKey.Payload = bson.M{"constructor": bson.M{"polluted": true}}
	requireContractError(t, ValidateDomainEventContract(unsafeKey, ContractModeRetained))

	unsafeInt := base
	unsafeInt.Payload = bson.M{"value": int64(9007199254740992)}
	requireContractError(t, ValidateDomainEventContract(unsafeInt, ContractModeRetained))

	nan := base
	nan.Payload = bson.M{"value": math.NaN()}
	requireContractError(t, ValidateDomainEventContract(nan, ContractModeRetained))

	invalidUTF8 := base
	invalidUTF8.Payload = bson.M{"value": string([]byte{0xff, 0xfe})}
	requireContractError(t, ValidateDomainEventContract(invalidUTF8, ContractModeRetained))

	tooLarge := base
	tooLarge.Payload = bson.M{"value": strings.Repeat("😀", DomainEventMaxJSONBytes/4)}
	requireContractError(t, ValidateDomainEventContract(tooLarge, ContractModeRetained))

	validShared := base
	shared := bson.M{"value": "shared ñ"}
	validShared.Payload = bson.M{"first": shared, "second": shared}
	if err := ValidateDomainEventContract(validShared, ContractModeRetained); err != nil {
		t.Fatalf("shared non-cyclic object rejected: %v", err)
	}

	invalidTopic := base
	invalidTopic.Topic = "unknown"
	requireContractError(t, ValidateDomainEventContract(invalidTopic, ContractModeRetained))
	noIdentity := base
	noIdentity.Topic = TopicDomain
	noIdentity.ChannelID = ""
	requireContractError(t, ValidateDomainEventContract(noIdentity, ContractModeRetained))
}

func TestDeliveryPolicyAgeBoundaryAndReplay(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	policy := DeliveryPolicy{
		Consumer:       "ephemeral",
		SchemaVersions: []int{1},
		AdminReplay:    false,
		MaxEventAgeMs:  MaxAge(300_000),
	}
	event := Envelope{
		SchemaVersion: 1,
		OccurredAt:    now,
		JournaledAt:   now,
		ExpiresAt:     now.Add(90 * 24 * time.Hour),
	}
	if got := EvaluateDeliveryPolicy(policy, event, now.Add(299_999*time.Millisecond)); got.Status != "eligible" {
		t.Fatalf("299999ms decision = %#v", got)
	}
	if got := EvaluateDeliveryPolicy(policy, event, now.Add(300_000*time.Millisecond)); got.Status != "skipped" ||
		got.Reason != "Event exceeds maxEventAgeMs 300000 for ephemeral" {
		t.Fatalf("300000ms decision = %#v", got)
	}
	if got := EvaluateDeliveryPolicy(policy, Envelope{SchemaVersion: 2, OccurredAt: now}, now); got.Status != "dead" ||
		got.Reason != "Unsupported schema version 2 for ephemeral" {
		t.Fatalf("schema decision = %#v", got)
	}
	if got := EvaluateDeliveryPolicy(policy, Envelope{SchemaVersion: 1}, now); got.Status != "dead" {
		t.Fatalf("invalid date decision = %#v", got)
	}
	future := event
	future.OccurredAt = now.Add(90 * 24 * time.Hour)
	if got := EvaluateDeliveryPolicy(policy, future, now.Add(299_999*time.Millisecond)); got.Status != "eligible" {
		t.Fatalf("future occurrence night before boundary = %#v", got)
	}
	if got := EvaluateDeliveryPolicy(policy, future, now.Add(300_000*time.Millisecond)); got.Status != "skipped" {
		t.Fatalf("future occurrence boundary = %#v", got)
	}
	replayPolicy := policy
	replayPolicy.AdminReplay = true
	if !CanAdminReplay(&replayPolicy, &event, now) {
		t.Fatal("eligible retained replay denied")
	}
	if CanAdminReplay(&policy, &event, now) || CanAdminReplay(nil, &event, now) {
		t.Fatal("disabled/missing replay policy allowed")
	}
	expired := event
	expired.ExpiresAt = now
	if CanAdminReplay(&replayPolicy, &expired, now) {
		t.Fatal("expired journal row replay allowed")
	}
}

func TestEnvelopeBSONRoundTripAndEventKeyUTF8(t *testing.T) {
	envelope := validTwitchEnvelope()
	envelope.OwnerUserID = "0123456789abcdef01234567"
	envelope.StreamID = "stream-日本語"
	document := envelope.BSON()
	// Round-trip through the decoded BSON document representation.
	roundTripped, err := EnvelopeFromBSON(document)
	if err != nil {
		t.Fatalf("EnvelopeFromBSON error: %v", err)
	}
	if roundTripped.ID != envelope.ID || roundTripped.EventKey != envelope.EventKey ||
		roundTripped.ChannelID != envelope.ChannelID || roundTripped.StreamID != envelope.StreamID ||
		roundTripped.OwnerUserID != envelope.OwnerUserID || roundTripped.Subject == nil ||
		roundTripped.Subject.ID != envelope.Subject.ID || roundTripped.SchemaVersion != 1 {
		t.Fatalf("round trip mismatch: %#v", roundTripped)
	}
	if roundTripped.Metadata["originalEventType"] != "channel.follow" {
		t.Fatalf("metadata lost: %#v", roundTripped.Metadata)
	}
	emptyMetadata := envelope
	emptyMetadata.Metadata = nil
	parsedEmpty, _ := EnvelopeFromBSON(emptyMetadata.BSON())
	if parsedEmpty.Metadata == nil || len(parsedEmpty.Metadata) != 0 {
		t.Fatalf("empty metadata not restored: %#v", parsedEmpty.Metadata)
	}
	key, err := BuildDomainEventKey("twitch-eventsub", "receipt-ñ😀 1", "channel.follow.received")
	if err != nil {
		t.Fatalf("BuildDomainEventKey error: %v", err)
	}
	want := "twitch-eventsub:receipt-%C3%B1%F0%9F%98%80%201:channel.follow.received"
	if key != want {
		t.Fatalf("event key = %q, want %q", key, want)
	}
	if _, err := BuildDomainEventKey(" ", "id", "type"); err == nil {
		t.Fatal("blank event key component accepted")
	}
}
