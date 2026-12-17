package domain

import (
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"dimacron/internal/wire"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ContractMode selects ingest (producer/write) or retained (trusted journal)
// validation. Only retained mode accepts the complete legacy pre-75e22ef
// Twitch row shape without a subject/owner.
type ContractMode string

const (
	ContractModeIngest   ContractMode = "ingest"
	ContractModeRetained ContractMode = "retained"
)

// InteractionEventTypes maps original EventSub interaction types to canonical
// journaled types.
var InteractionEventTypes = map[string]string{
	"channel.poll.begin":          "channel.poll.began",
	"channel.poll.progress":       "channel.poll.updated",
	"channel.poll.end":            "channel.poll.ended",
	"channel.prediction.begin":    "channel.prediction.began",
	"channel.prediction.progress": "channel.prediction.updated",
	"channel.prediction.lock":     "channel.prediction.locked",
	"channel.prediction.end":      "channel.prediction.ended",
}

// HypeTrainEventTypes maps original EventSub hype-train types to journaled
// types.
var HypeTrainEventTypes = map[string]string{
	"channel.hype_train.begin":    "channel.hype_train.began",
	"channel.hype_train.progress": "channel.hype_train.updated",
	"channel.hype_train.end":      "channel.hype_train.ended",
}

// AdBreakEventTypes maps original EventSub ad-break types to journaled types.
var AdBreakEventTypes = map[string]string{
	"channel.ad_break.begin": "channel.ad_break.began",
}

// TwitchGoalEventTypes maps original EventSub Twitch goal types to journaled
// types.
var TwitchGoalEventTypes = map[string]string{
	"channel.goal.begin":    "channel.goal.began",
	"channel.goal.progress": "channel.goal.updated",
	"channel.goal.end":      "channel.goal.ended",
}

// TwitchDomainEventTypes preserves the complete shipped original-type mapping.
var TwitchDomainEventTypes = map[string]string{
	"channel.poll.begin":           "channel.poll.began",
	"channel.poll.progress":        "channel.poll.updated",
	"channel.poll.end":             "channel.poll.ended",
	"channel.prediction.begin":     "channel.prediction.began",
	"channel.prediction.progress":  "channel.prediction.updated",
	"channel.prediction.lock":      "channel.prediction.locked",
	"channel.prediction.end":       "channel.prediction.ended",
	"channel.hype_train.begin":     "channel.hype_train.began",
	"channel.hype_train.progress":  "channel.hype_train.updated",
	"channel.hype_train.end":       "channel.hype_train.ended",
	"channel.ad_break.begin":       "channel.ad_break.began",
	"channel.goal.begin":           "channel.goal.began",
	"channel.goal.progress":        "channel.goal.updated",
	"channel.goal.end":             "channel.goal.ended",
	"channel.bits.use":             "channel.bits.received",
	"channel.cheer":                "channel.bits.received",
	"channel.bit.use":              "channel.bits.received",
	"channel.follow":               "channel.follow.received",
	"channel.raid":                 "channel.raid.received",
	"channel.chat.notification":    "channel.chat.notification",
	"channel.subscribe":            "channel.subscription.received",
	"channel.subscription.message": "channel.subscription.received",
	"channel.subscription.gift":    "channel.subscription.gifted",
	"channel.subscription.end":     "channel.subscription.ended",
	"stream.online":                "stream.started",
	"stream.offline":               "stream.ended",
}

// LiveEventDomainTypes contains the live-state-only types excluded from widget
// actions and stream analytics.
var LiveEventDomainTypes = []string{
	"channel.hype_train.began",
	"channel.hype_train.updated",
	"channel.hype_train.ended",
	"channel.ad_break.began",
	"channel.goal.began",
	"channel.goal.updated",
	"channel.goal.ended",
}

// PolarPlanEventTypes is the exact event-type list accepted by polar-plan-v1.
var PolarPlanEventTypes = []string{
	"billing.order.paid",
	"billing.subscription.updated",
	"billing.customer.state.changed",
	"provider.polar.subscription.created",
	"provider.polar.subscription.active",
	"provider.polar.subscription.canceled",
	"provider.polar.subscription.uncanceled",
	"provider.polar.subscription.past_due",
	"provider.polar.subscription.revoked",
	"provider.polar.benefit_grant.created",
	"provider.polar.benefit_grant.updated",
	"provider.polar.benefit_grant.cycled",
	"provider.polar.benefit_grant.revoked",
}

// GiftPackProductIDs matches GIFT_PACK_PAIRS productId order.
var GiftPackProductIDs = []string{
	"6e0c530d-affc-44be-a51b-e11453ef1fa7",
	"815d0efe-1d23-4fca-8762-ae3a9253b0bc",
	"7d0d5f0e-102a-4255-abf3-6f379e2da4ce",
}

var polarDomainEventTypes = map[string]string{
	"order.paid":             "billing.order.paid",
	"subscription.updated":   "billing.subscription.updated",
	"customer.state_changed": "billing.customer.state.changed",
}

var (
	goalItemKeyPattern   = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)
	ownerObjectIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{24}$`)
	currencyPattern      = regexp.MustCompile(`^[a-z]{3}$`)
	twitchGoalIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	digitsPattern        = regexp.MustCompile(`^[0-9]{1,15}$`)
	liveTimestampPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T`)
)

// JournalDomainEventInput models a pre-persistence event for contract
// validation. Optional pointers distinguish an omitted field from a zero value.
type JournalDomainEventInput struct {
	ID               bson.ObjectID
	EventKey         string
	HasEventKey      bool
	Source           string
	SourceEventID    string
	Type             string
	Topic            Topic
	SchemaVersion    *int
	OwnerUserID      string
	ChannelID        string
	StreamID         string
	Subject          *Subject
	OccurredAt       *time.Time
	JournaledAt      *time.Time
	ExpiresAt        *time.Time
	RetentionSeconds *float64
	Payload          bson.M
	Metadata         bson.M
}

type contractFields struct {
	id               bson.ObjectID
	hasID            bool
	eventKey         string
	hasEventKey      bool
	source           string
	sourceEventID    string
	eventType        string
	topic            Topic
	schemaVersion    int
	hasSchemaVersion bool
	ownerUserID      string
	hasOwner         bool
	channelID        string
	hasChannel       bool
	streamID         string
	hasStream        bool
	subject          *Subject
	occurredAt       time.Time
	hasOccurred      bool
	journaledAt      time.Time
	hasJournaled     bool
	expiresAt        time.Time
	hasExpires       bool
	retentionSeconds *float64
	payload          bson.M
	metadata         bson.M
	hasMetadata      bool
}

// ValidateDomainEventContract validates a retained or ingest envelope. The
// default mode is retained, matching validateDomainEventContract's default.
func ValidateDomainEventContract(event Envelope, modes ...ContractMode) error {
	mode := ContractModeRetained
	if len(modes) > 0 && modes[0] != "" {
		mode = modes[0]
	}
	schemaVersion := event.SchemaVersion
	if schemaVersion == 0 {
		schemaVersion = 1
	}
	metadata := event.Metadata
	fields := contractFields{
		id:               event.ID,
		hasID:            !event.ID.IsZero(),
		eventKey:         event.EventKey,
		hasEventKey:      event.EventKey != "",
		source:           event.Source,
		sourceEventID:    event.SourceEventID,
		eventType:        event.Type,
		topic:            event.Topic,
		schemaVersion:    schemaVersion,
		hasSchemaVersion: true,
		ownerUserID:      event.OwnerUserID,
		hasOwner:         event.OwnerUserID != "",
		channelID:        event.ChannelID,
		hasChannel:       event.ChannelID != "",
		streamID:         event.StreamID,
		hasStream:        event.StreamID != "",
		subject:          event.Subject,
		occurredAt:       event.OccurredAt,
		hasOccurred:      !event.OccurredAt.IsZero(),
		journaledAt:      event.JournaledAt,
		hasJournaled:     !event.JournaledAt.IsZero(),
		expiresAt:        event.ExpiresAt,
		hasExpires:       !event.ExpiresAt.IsZero(),
		payload:          event.Payload,
		metadata:         metadata,
		hasMetadata:      metadata != nil,
	}
	return validateContractFields(fields, mode)
}

// ValidateJournalContract validates a pre-persistence journal input in ingest
// or retained mode. Ingest mode is the default expected for this helper's
// callers, but the mode argument is honored explicitly.
func ValidateJournalContract(input JournalDomainEventInput, mode ContractMode) error {
	if mode == "" {
		mode = ContractModeIngest
	}
	fields := contractFields{
		id:               input.ID,
		hasID:            !input.ID.IsZero(),
		eventKey:         input.EventKey,
		hasEventKey:      input.HasEventKey || input.EventKey != "",
		source:           input.Source,
		sourceEventID:    input.SourceEventID,
		eventType:        input.Type,
		topic:            input.Topic,
		ownerUserID:      input.OwnerUserID,
		hasOwner:         input.OwnerUserID != "",
		channelID:        input.ChannelID,
		hasChannel:       input.ChannelID != "",
		streamID:         input.StreamID,
		hasStream:        input.StreamID != "",
		subject:          input.Subject,
		retentionSeconds: input.RetentionSeconds,
		payload:          input.Payload,
		metadata:         input.Metadata,
		hasMetadata:      input.Metadata != nil,
	}
	if input.SchemaVersion != nil {
		fields.schemaVersion = *input.SchemaVersion
		fields.hasSchemaVersion = true
	} else {
		fields.schemaVersion = 1
		fields.hasSchemaVersion = true
	}
	if input.OccurredAt != nil {
		fields.occurredAt = *input.OccurredAt
		fields.hasOccurred = true
	}
	if input.JournaledAt != nil {
		fields.journaledAt = *input.JournaledAt
		fields.hasJournaled = true
	}
	if input.ExpiresAt != nil {
		fields.expiresAt = *input.ExpiresAt
		fields.hasExpires = true
	}
	return validateContractFields(fields, mode)
}

func validateContractFields(f contractFields, mode ContractMode) error {
	checker := &contractChecker{}
	checker.text(f.source, "source")
	checker.text(f.sourceEventID, "sourceEventId")
	checker.text(f.eventType, "type")
	if !checker.require(f.topic == TopicChannel || f.topic == TopicActivity || f.topic == TopicTelemetry || f.topic == TopicDomain, "topic is invalid") {
		return checker.err
	}
	if !f.hasSchemaVersion {
		f.schemaVersion = 1
	} else if !checker.count(int64(f.schemaVersion), "schemaVersion", 1) {
		return checker.err
	}
	if f.retentionSeconds != nil {
		value := *f.retentionSeconds
		if !checker.require(!math.IsNaN(value) && !math.IsInf(value, 0), "retentionSeconds must be finite numbers") {
			return checker.err
		}
		limit := DomainEventRetentionSeconds[f.topic]
		if !checker.require(value > 0 && value <= float64(limit), "retentionSeconds exceeds the topic retention limit or is not positive") {
			return checker.err
		}
	}
	if f.hasChannel || f.topic == TopicChannel {
		checker.text(f.channelID, "channelID")
	}
	if f.hasStream {
		checker.text(f.streamID, "streamID")
	}
	if f.hasOwner {
		checker.require(ownerObjectIDPattern.MatchString(f.ownerUserID), "ownerUserId must be an internal user ObjectId")
	}
	if f.subject != nil {
		checker.text(f.subject.Provider, "subject.provider")
		checker.text(f.subject.Kind, "subject.kind")
		checker.text(f.subject.ID, "subject.id")
		checker.require(f.subject.Kind == "streaming-account" || f.subject.Kind == "integration-account" ||
			f.subject.Kind == "customer" || f.subject.Kind == "resource", "subject.kind is invalid")
	}
	checker.require(f.topic == TopicChannel || f.subject != nil || f.hasOwner, "requires a subject or owner identity")
	if f.hasOccurred {
		checker.date(f.occurredAt, "occurredAt", true)
	}
	if f.hasEventKey {
		checker.text(f.eventKey, "eventKey")
		if !f.hasOccurred {
			checker.fail("occurredAt must be a valid date")
		} else {
			checker.date(f.occurredAt, "occurredAt", true)
		}
	}
	if f.hasJournaled {
		checker.date(f.journaledAt, "journaledAt", true)
	}
	if f.hasExpires {
		checker.date(f.expiresAt, "expiresAt", true)
	}
	payload, _ := checker.record(f.payload, "payload")
	metadata := map[string]any{}
	if f.hasMetadata {
		metadata, _ = checker.record(f.metadata, "metadata")
	}
	if checker.err != nil {
		return checker.err
	}
	checkContractJSON(checker, map[string]any{"payload": payload, "metadata": metadata}, false)
	if checker.err != nil {
		return checker.err
	}
	if f.source == "goals-custom" {
		validateGoalsCustomContract(checker, f, payload, f.schemaVersion)
		return checker.err
	}
	twitch := f.source == "twitch-eventsub" || f.source == "twitch-eventsub-test"
	polar := f.source == "polar-webhook"
	if !twitch && !polar {
		return nil
	}
	if f.schemaVersion != 1 {
		checker.fail("unsupported schemaVersion for " + f.source)
		return checker.err
	}
	originalRaw, originalExists := lookupField(metadata, "originalEventType")
	if !originalExists {
		checker.fail("metadata.originalEventType is required and must be a nonblank string")
		return checker.err
	}
	original, _ := checker.text(originalRaw, "metadata.originalEventType")
	if checker.err != nil {
		return checker.err
	}
	if twitch {
		validateTwitchContract(checker, f, metadata, payload, original, mode)
		return checker.err
	}
	validatePolarContract(checker, f, metadata, payload, original)
	return checker.err
}

func validateGoalsCustomContract(checker *contractChecker, f contractFields, payload map[string]any, schemaVersion int) {
	if !checker.require(f.eventType == "goal.item.added" && f.topic == TopicDomain && schemaVersion == 1, "invalid goals-custom envelope") {
		return
	}
	checker.text(f.channelID, "channelID")
	if f.subject == nil || f.subject.Provider != "goals-custom" || f.subject.Kind != "streaming-account" || f.subject.ID != f.channelID {
		checker.fail("invalid goals-custom subject")
		return
	}
	itemKey, ok := payload["itemKey"].(string)
	if !ok || !goalItemKeyPattern.MatchString(itemKey) {
		checker.fail("invalid goal itemKey")
		return
	}
	quantity, ok := numericInt64(payload["quantity"])
	if !ok || quantity < 1 || quantity > 1_000_000_000 {
		checker.fail("invalid goal quantity")
		return
	}
	if len(payload) != 2 {
		checker.fail("invalid goals-custom payload")
	}
}

func validateTwitchContract(checker *contractChecker, f contractFields, metadata, payload map[string]any, original string, mode ContractMode) {
	subscriptionRaw, subscriptionExists := payload["subscription"]
	var subscription map[string]any
	var condition map[string]any
	if subscriptionExists {
		subscription, _ = plainRecord(subscriptionRaw)
		if subscription != nil {
			if conditionRaw, exists := lookupField(subscription, "condition"); exists {
				condition, _ = plainRecord(conditionRaw)
			}
		}
	}
	outgoingRaid := original == "channel.raid" && raidConditionOutgoing(condition)
	normalizedType, knownType := TwitchDomainEventTypes[original]
	if !knownType {
		normalizedType = ""
	}
	expectedType := normalizedType
	if original == "channel.raid" && outgoingRaid {
		expectedType = "channel.raid.sent"
	}
	if !checker.require(knownType && expectedType == f.eventType && f.topic == TopicChannel, "Twitch source/type/topic/originalEventType mismatch") {
		return
	}
	if subscription == nil {
		checker.fail("payload.subscription must be a plain record")
		return
	}
	eventRaw, eventExists := payload["event"]
	event, eventOK := plainRecord(eventRaw)
	if !eventExists || !eventOK {
		checker.fail("payload.event must be a plain record")
		return
	}
	conditionRaw, conditionExists := lookupField(subscription, "condition")
	if conditionExists {
		var ok bool
		condition, ok = plainRecord(conditionRaw)
		if !ok {
			checker.fail("subscription.condition must be a plain record")
			return
		}
	}
	legacySubject := false
	if mode == ContractModeRetained && f.subject == nil && !f.hasOwner && original != "channel.raid" &&
		!metadataHasKey(metadata, "durableChatHandled") && !metadataHasKey(metadata, "durableDefenseHandled") &&
		f.schemaVersion == 1 && f.hasID && f.hasEventKey &&
		f.eventKey == rawEventKey(f.source, f.sourceEventID, f.eventType) &&
		f.hasOccurred && f.hasJournaled && f.hasExpires && metadataString(metadata, "subscriptionID") &&
		metadataString(metadata, "subscriptionVersion") && metadataString(metadata, "messageTimestamp") {
		legacySubject = true
	}
	subjectOK := f.subject != nil && f.subject.Provider == "twitch" && f.subject.Kind == "streaming-account" && f.subject.ID == f.channelID
	if !checker.require(legacySubject || subjectOK, "Twitch subject/channelID mismatch") {
		return
	}
	subscriptionTypeRaw, exists := lookupField(subscription, "type")
	if !exists || !checker.require(subscriptionTypeRaw == original, "Twitch subscription.type/originalEventType mismatch") {
		checker.fail("Twitch subscription.type/originalEventType mismatch")
		return
	}
	if value, ok := lookupField(subscription, "id"); ok {
		checker.text(value, "subscription.id")
	}
	if value, ok := lookupField(subscription, "version"); ok {
		expectedVersion := "1"
		if original == "channel.follow" || strings.HasPrefix(original, "channel.hype_train.") {
			expectedVersion = "2"
		}
		if !checker.require(value == expectedVersion, "unsupported Twitch subscription.version") {
			return
		}
	}
	if value, ok := lookupField(subscription, "cost"); ok {
		checker.count(value, "subscription.cost", 0)
	}
	if value, ok := lookupField(subscription, "created_at"); ok {
		checker.date(value, "subscription.created_at", false)
	}
	if conditionExists {
		for _, field := range []string{"broadcaster_user_id", "to_broadcaster_user_id", "from_broadcaster_user_id"} {
			value, valueExists := lookupField(condition, field)
			if original == "channel.raid" && field != "broadcaster_user_id" && valueExists {
				if valueString, isString := value.(string); isString && valueString == "" {
					opposite := "from_broadcaster_user_id"
					if field == "from_broadcaster_user_id" {
						opposite = "to_broadcaster_user_id"
					}
					oppositeValue, _ := lookupField(condition, opposite)
					oppositeString, oppositeIsString := oppositeValue.(string)
					eventOpposite, _ := lookupField(event, opposite)
					if oppositeIsString && oppositeString != "" && eventOpposite == oppositeString {
						continue
					}
				}
			}
			if valueExists {
				var expected any = f.channelID
				if field == "from_broadcaster_user_id" {
					if eventValue, eventExists := lookupField(event, "from_broadcaster_user_id"); eventExists {
						expected = eventValue
					} else {
						expected = nil
					}
				}
				if !checker.require(valuesEqual(value, expected), "subscription.condition."+field+" mismatch") {
					return
				}
			}
		}
	}
	for _, pair := range [][2]string{{"subscriptionID", "id"}, {"subscriptionVersion", "version"}} {
		metaKey, subKey := pair[0], pair[1]
		if value, ok := lookupField(metadata, metaKey); ok {
			expected := ""
			if subValue, subExists := lookupField(subscription, subKey); subExists {
				if text, isString := subValue.(string); isString {
					expected = text
				} else if subValue != nil {
					expected = "\x00invalid"
				}
			}
			if !checker.require(value == expected, "metadata."+metaKey+" mismatch") {
				return
			}
		}
	}
	if original == "channel.raid" && conditionExists {
		fromValue, _ := lookupField(condition, "from_broadcaster_user_id")
		toValue, _ := lookupField(condition, "to_broadcaster_user_id")
		if !checker.require(!(isTruthy(fromValue) && isTruthy(toValue)), "raid condition must specify one direction") {
			return
		}
	}
	channelField := "broadcaster_user_id"
	if original == "channel.raid" {
		if outgoingRaid {
			channelField = "from_broadcaster_user_id"
		} else {
			channelField = "to_broadcaster_user_id"
		}
	}
	channelValue, channelExists := lookupField(event, channelField)
	if !channelExists {
		checker.fail("event." + channelField + " is required and must be a nonblank string")
		return
	}
	text, ok := checker.text(channelValue, "event."+channelField)
	if !ok {
		return
	}
	if !checker.require(text == f.channelID, "Twitch payload/channelID mismatch") {
		return
	}
	if value, ok := lookupField(event, "broadcaster_user_id"); ok {
		if !checker.require(value == f.channelID, "Twitch broadcaster/channelID mismatch") {
			return
		}
	}
	if original == "channel.chat.notification" {
		validateTwitchChatNotification(checker, event)
		if checker.err != nil {
			return
		}
	}
	if _, ok := InteractionEventTypes[original]; ok {
		occurredAtText := metadataTimestampOrOccurred(metadata, f)
		if err := validateInteractionPayload(original, event, occurredAtText, f.sourceEventID); err != nil {
			checker.fail(err.Error())
			return
		}
	}
	if _, ok := HypeTrainEventTypes[original]; ok {
		occurredAtText := metadataTimestampOrOccurred(metadata, f)
		if err := validateHypeTrainPayload(original, event, occurredAtText); err != nil {
			checker.fail(err.Error())
			return
		}
	}
	if _, ok := AdBreakEventTypes[original]; ok {
		if err := validateAdBreakPayload(event); err != nil {
			checker.fail(err.Error())
			return
		}
	}
	if _, ok := TwitchGoalEventTypes[original]; ok {
		if err := validateTwitchGoalPayload(original, event); err != nil {
			checker.fail(err.Error())
			return
		}
	}
	if original == "channel.raid" {
		fromValue, exists := lookupField(event, "from_broadcaster_user_id")
		if !exists {
			checker.fail("event.from_broadcaster_user_id is required and must be a nonblank string")
			return
		}
		if _, ok := checker.text(fromValue, "event.from_broadcaster_user_id"); !ok {
			return
		}
		viewers, exists := lookupField(event, "viewers")
		if !exists {
			checker.fail("event.viewers must be a safe integer >= 0")
			return
		}
		if !checker.count(viewers, "event.viewers", 0) {
			return
		}
	}
	if original == "channel.follow" || original == "channel.subscribe" ||
		original == "channel.subscription.message" || original == "channel.subscription.end" {
		value, exists := lookupField(event, "user_id")
		if !exists {
			checker.fail("event.user_id is required and must be a nonblank string")
			return
		}
		if _, ok := checker.text(value, "event.user_id"); !ok {
			return
		}
	}
	if f.eventType == "channel.bits.received" {
		value, exists := lookupField(event, "bits")
		if !exists {
			checker.fail("event.bits must be a safe integer >= 1")
			return
		}
		if !checker.count(value, "event.bits", 1) {
			return
		}
	}
	if original == "stream.online" {
		value, exists := lookupField(event, "id")
		if !exists {
			checker.fail("event.id is required and must be a nonblank string")
			return
		}
		streamEventID, ok := checker.text(value, "event.id")
		if !ok {
			return
		}
		if !checker.require(f.hasStream && f.streamID == streamEventID, "Twitch streamID/event.id mismatch") {
			return
		}
	}
	for _, field := range []string{"total", "cumulative_months", "duration_months", "months"} {
		if value, exists := lookupField(event, field); exists {
			minimum := int64(0)
			if field == "total" && !strings.HasPrefix(original, "channel.hype_train.") {
				minimum = 1
			}
			if !checker.count(value, "event."+field, minimum) {
				return
			}
		}
	}
	for _, field := range []string{"cumulative_total", "streak_months"} {
		if value, exists := lookupField(event, field); exists && value != nil {
			if !checker.count(value, "event."+field, 0) {
				return
			}
		}
	}
	for _, field := range []string{"is_anonymous", "is_gift"} {
		if value, exists := lookupField(event, field); exists {
			_, ok := value.(bool)
			if !checker.require(ok, "event."+field+" must be boolean") {
				return
			}
		}
	}
	for _, field := range []string{"tier", "sub_tier", "subscription_tier"} {
		if value, exists := lookupField(event, field); exists {
			text, isString := value.(string)
			if !checker.require(isString && (text == "1000" || text == "2000" || text == "3000" || text == "Prime"), "event."+field+" is invalid") {
				return
			}
		}
	}
	for _, field := range []string{"user_id", "user_login", "user_name", "broadcaster_user_login", "broadcaster_user_name",
		"to_broadcaster_user_login", "to_broadcaster_user_name", "from_broadcaster_user_login", "from_broadcaster_user_name"} {
		if value, exists := lookupField(event, field); exists && value != nil {
			if _, ok := value.(string); !checker.require(ok, "event."+field+" must be a string") {
				return
			}
		}
	}
	for _, field := range []string{"followed_at", "started_at", "subscribed_at", "ended_at"} {
		if value, exists := lookupField(event, field); exists {
			if _, ok := checker.date(value, "event."+field, false); !ok {
				return
			}
		}
	}
	if value, exists := lookupField(metadata, "messageTimestamp"); exists && value != "" {
		if _, ok := checker.date(value, "metadata.messageTimestamp", false); !ok {
			return
		}
	}
	var occurredCandidate any
	hasOccurredCandidate := false
	switch original {
	case "channel.follow":
		if value, exists := lookupField(event, "followed_at"); exists && value != nil {
			occurredCandidate = value
			hasOccurredCandidate = true
		} else if value, exists := lookupField(metadata, "messageTimestamp"); exists && value != nil {
			occurredCandidate = value
			hasOccurredCandidate = true
		}
	case "stream.online":
		if value, exists := lookupField(event, "started_at"); exists && value != nil {
			occurredCandidate = value
			hasOccurredCandidate = true
		} else if value, exists := lookupField(metadata, "messageTimestamp"); exists && value != nil {
			occurredCandidate = value
			hasOccurredCandidate = true
		}
	default:
		if value, exists := lookupField(metadata, "messageTimestamp"); exists && value != nil && value != "" {
			occurredCandidate = value
			hasOccurredCandidate = true
		}
	}
	if hasOccurredCandidate {
		if candidateString, isString := occurredCandidate.(string); isString && candidateString != "" {
			parsed, err := time.Parse(time.RFC3339Nano, candidateString)
			if err != nil {
				checker.fail("Twitch occurredAt/payload timestamp mismatch")
				return
			}
			if !f.hasOccurred || f.occurredAt.UnixMilli() != parsed.UnixMilli() {
				checker.fail("Twitch occurredAt/payload timestamp mismatch")
				return
			}
		}
	}
	if value, exists := lookupField(metadata, "messageRetry"); exists {
		if !checker.count(value, "metadata.messageRetry", 0) {
			return
		}
	}
	for _, field := range []string{"staleRetry", "durableChatHandled", "durableDefenseHandled"} {
		if value, exists := lookupField(metadata, field); exists {
			if _, ok := value.(bool); !checker.require(ok, "metadata."+field+" must be boolean") {
				return
			}
		}
	}
	if durable, exists := lookupField(metadata, "durableDefenseHandled"); exists && durable == true {
		valid := f.source == "twitch-eventsub" && !outgoingRaid && (original == "channel.follow" || original == "channel.raid")
		if !checker.require(valid, "invalid durableDefenseHandled scope") {
			return
		}
	}
}

func validateTwitchChatNotification(checker *contractChecker, event map[string]any) {
	noticeValue, exists := lookupField(event, "notice_type")
	if !exists {
		checker.fail("event.notice_type is required and must be a nonblank string")
		return
	}
	noticeType, ok := checker.text(noticeValue, "event.notice_type")
	if !ok {
		return
	}
	messageID, exists := lookupField(event, "message_id")
	if !exists {
		checker.fail("event.message_id is required and must be a nonblank string")
		return
	}
	if _, ok := checker.text(messageID, "event.message_id"); !ok {
		return
	}
	anonymousValue, exists := lookupField(event, "chatter_is_anonymous")
	anonymous, anonymousOK := anonymousValue.(bool)
	if !exists || !anonymousOK {
		checker.fail("event.chatter_is_anonymous must be boolean")
		return
	}
	for _, field := range []string{"chatter_user_id", "chatter_user_login", "chatter_user_name", "system_message"} {
		value, exists := lookupField(event, field)
		if !exists {
			checker.fail("event." + field + " must be a string")
			return
		}
		if _, ok := value.(string); !checker.require(ok, "event."+field+" must be a string") {
			return
		}
	}
	if !anonymous {
		value, exists := lookupField(event, "chatter_user_id")
		if !exists {
			checker.fail("event.chatter_user_id is required and must be a nonblank string")
			return
		}
		if _, ok := checker.text(value, "event.chatter_user_id"); !ok {
			return
		}
	}
	messageRaw, exists := lookupField(event, "message")
	if !exists {
		checker.fail("event.message must be a plain record")
		return
	}
	message, ok := plainRecord(messageRaw)
	if !ok {
		checker.fail("event.message must be a plain record")
		return
	}
	textValue, textExists := lookupField(message, "text")
	_, textOK := textValue.(string)
	_, fragmentsOK := arrayValues(message["fragments"])
	if !textExists || !textOK || !fragmentsOK {
		checker.fail("event.message must contain text and fragments")
		return
	}
	if noticeType == "watch_streak" {
		raw, exists := lookupField(event, "watch_streak")
		if !exists {
			checker.fail("event.watch_streak must be a plain record")
			return
		}
		record, ok := plainRecord(raw)
		if !ok {
			checker.fail("event.watch_streak must be a plain record")
			return
		}
		value, exists := lookupField(record, "streak_count")
		if !exists {
			checker.fail("event.watch_streak.streak_count must be a safe integer >= 1")
			return
		}
		if !checker.count(value, "event.watch_streak.streak_count", 1) {
			return
		}
		value, exists = lookupField(record, "channel_points_awarded")
		if !exists {
			checker.fail("event.watch_streak.channel_points_awarded must be a safe integer >= 0")
			return
		}
		checker.count(value, "event.watch_streak.channel_points_awarded", 0)
	}
	if noticeType == "modiversary" {
		raw, exists := lookupField(event, "modiversary")
		if !exists {
			checker.fail("event.modiversary must be a plain record")
			return
		}
		record, ok := plainRecord(raw)
		if !ok {
			checker.fail("event.modiversary must be a plain record")
			return
		}
		value, exists := lookupField(record, "months")
		if !exists {
			checker.fail("event.modiversary.months must be a safe integer >= 1")
			return
		}
		checker.count(value, "event.modiversary.months", 1)
	}
}

func validatePolarContract(checker *contractChecker, f contractFields, metadata, payload map[string]any, original string) {
	mapped, isMapped := polarDomainEventTypes[original]
	expectedType := "provider.polar." + original
	if isMapped {
		expectedType = mapped
	}
	if !checker.require(f.eventType == expectedType && f.topic == TopicDomain, "Polar source/type/topic/originalEventType mismatch") {
		return
	}
	if !checker.require(!f.hasChannel && !f.hasStream, "Polar events must not fabricate Twitch channel/stream identity") {
		return
	}
	if !checker.require(f.subject != nil && f.subject.Provider == "polar", "Polar subject provider mismatch") {
		return
	}
	if !checker.require(f.hasOccurred, "Polar occurredAt is required") {
		return
	}
	for _, field := range []string{"externalCustomerId", "legacyTwitchChannelId"} {
		if value, exists := lookupField(metadata, field); exists {
			if _, ok := checker.text(value, "metadata."+field); !ok {
				return
			}
		}
	}
	if !isMapped {
		unmapped, exists := lookupField(metadata, "unmapped")
		if !checker.require(exists && unmapped == true, "Polar provider events require unmapped=true") {
			return
		}
		providerRaw, exists := payload["providerData"]
		if !exists {
			checker.fail("payload.providerData must be a plain record")
			return
		}
		data, ok := plainRecord(providerRaw)
		if !ok {
			checker.fail("payload.providerData must be a plain record")
			return
		}
		idValue, exists := lookupField(data, "id")
		if !exists {
			checker.fail("providerData.id is required and must be a nonblank string")
			return
		}
		if _, ok := checker.text(idValue, "providerData.id"); !ok {
			return
		}
		var customer map[string]any
		if rawCustomer, exists := lookupField(data, "customer"); exists && rawCustomer != nil {
			record, ok := plainRecord(rawCustomer)
			if !ok {
				checker.fail("providerData.customer must be a plain record")
				return
			}
			customer = record
		}
		if rawDataCustomerID, hasData := lookupField(data, "customerId"); hasData && rawDataCustomerID != nil && customer != nil {
			if rawCustomerID, hasCustomer := lookupField(customer, "id"); hasCustomer && rawCustomerID != nil {
				if !checker.require(valuesEqual(rawDataCustomerID, rawCustomerID), "Polar providerData customer identities mismatch") {
					return
				}
			}
		}
		var customerID any
		hasCustomerID := false
		if strings.HasPrefix(original, "customer.") {
			customerID = data["id"]
			hasCustomerID = true
		} else if value, exists := lookupField(data, "customerId"); exists && value != nil {
			customerID = value
			hasCustomerID = true
		} else if customer != nil {
			if value, exists := lookupField(customer, "id"); exists && value != nil {
				customerID = value
				hasCustomerID = true
			}
		}
		if hasCustomerID {
			if _, ok := checker.text(customerID, "providerData.customerId"); !ok {
				return
			}
		}
		expectedKind := "resource"
		expectedID := idValue
		if hasCustomerID {
			expectedKind = "customer"
			expectedID = customerID
		}
		if f.subject == nil || f.subject.Kind != expectedKind || !valuesEqual(f.subject.ID, expectedID) {
			checker.fail("Polar providerData/subject mismatch")
			return
		}
		return
	}
	if value, exists := lookupField(metadata, "unmapped"); exists {
		boolean, isBool := value.(bool)
		if !checker.require(isBool && !boolean, "mapped Polar event cannot be unmapped") {
			return
		}
	}
	customerValue, exists := payload["customerId"]
	if !exists {
		checker.fail("payload.customerId is required and must be a nonblank string")
		return
	}
	customerID, ok := checker.text(customerValue, "payload.customerId")
	if !ok {
		return
	}
	if f.subject == nil || f.subject.Kind != "customer" || f.subject.ID != customerID {
		checker.fail("Polar customerId/subject mismatch")
		return
	}
	for _, field := range []string{"orderId", "subscriptionId", "productId", "status"} {
		if value, exists := payload[field]; exists {
			if _, ok := checker.text(value, "payload."+field); !ok {
				return
			}
		}
	}
	if value, exists := payload["cadence"]; exists {
		if !checker.require(value == "monthly" || value == "yearly", "payload.cadence is invalid") {
			return
		}
	}
	if value, exists := payload["periodEnd"]; exists && value != nil {
		if _, ok := checker.date(value, "payload.periodEnd", false); !ok {
			return
		}
	}
	if value, exists := payload["currency"]; exists {
		text, isString := value.(string)
		if !checker.require(isString && currencyPattern.MatchString(text), "invalid currency") {
			return
		}
	}
	if value, exists := payload["amount"]; exists {
		if !checker.count(value, "payload.amount", 0) {
			return
		}
	}
	if value, exists := payload["cancelAtPeriodEnd"]; exists {
		if _, ok := value.(bool); !checker.require(ok, "invalid cancelAtPeriodEnd") {
			return
		}
	}
	for _, field := range []string{"endedAt", "trialStart", "trialEnd"} {
		if value, exists := payload[field]; exists {
			if _, ok := checker.date(value, "payload."+field, false); !ok {
				return
			}
		}
	}
	if value, exists := payload["paid"]; exists {
		if _, ok := value.(bool); !checker.require(ok, "payload.paid must be boolean") {
			return
		}
	}
	if value, exists := payload["totalAmount"]; exists {
		if !checker.count(value, "payload.totalAmount", 0) {
			return
		}
	}
	if original == "order.paid" {
		if _, ok := payload["orderId"]; !ok {
			checker.fail("payload.orderId is required and must be a nonblank string")
			return
		}
		if _, ok := checker.text(payload["orderId"], "payload.orderId"); !ok {
			return
		}
		if _, ok := payload["status"]; !ok {
			checker.fail("payload.status is required and must be a nonblank string")
			return
		}
		if _, ok := checker.text(payload["status"], "payload.status"); !ok {
			return
		}
		if paid, _ := payload["paid"].(bool); !checker.require(paid, "Polar order.paid requires paid=true") {
			return
		}
		if _, exists := payload["subscriptionId"]; exists {
			if _, hasCadence := payload["cadence"]; !checker.require(hasCadence, "Polar subscription order requires cadence") {
				return
			}
		}
	} else if original == "subscription.updated" {
		for _, field := range []string{"subscriptionId", "productId", "status", "cadence"} {
			if _, exists := payload[field]; !exists {
				checker.fail("payload." + field + " is required and must be a nonblank string")
				return
			}
			if _, ok := checker.text(payload[field], "payload."+field); !ok {
				return
			}
		}
	}
	activeRaw, hasActive := payload["activeSubscriptions"]
	grantedRaw, hasGranted := payload["grantedBenefits"]
	if hasActive || hasGranted {
		if !checker.require(original == "customer.state_changed", "entitlement snapshots require customer.state_changed") {
			return
		}
		active, activeOK := arrayValues(activeRaw)
		granted, grantedOK := arrayValues(grantedRaw)
		if !checker.require(activeOK && grantedOK, "both entitlement arrays are required") {
			return
		}
		for _, raw := range active {
			record, ok := plainRecord(raw)
			if !ok {
				checker.fail("entitlement subscription must be a plain record")
				return
			}
			for _, field := range []string{"id", "productId", "status"} {
				value, exists := lookupField(record, field)
				if !exists {
					checker.fail("subscription." + field + " is required and must be a nonblank string")
					return
				}
				if _, ok := checker.text(value, "subscription."+field); !ok {
					return
				}
			}
			for _, field := range []string{"currentPeriodEnd", "endsAt", "trialStart", "trialEnd"} {
				if value, exists := lookupField(record, field); exists && value != nil {
					if _, ok := checker.date(value, "subscription."+field, false); !ok {
						return
					}
				}
			}
		}
		for _, raw := range granted {
			record, ok := plainRecord(raw)
			if !ok {
				checker.fail("entitlement grant must be a plain record")
				return
			}
			for _, field := range []string{"id", "benefitId"} {
				value, exists := lookupField(record, field)
				if !exists {
					checker.fail("grant." + field + " is required and must be a nonblank string")
					return
				}
				if _, ok := checker.text(value, "grant."+field); !ok {
					return
				}
			}
		}
	}
	if original == "customer.state_changed" {
		if _, exists := payload["meters"]; !exists {
			checker.fail("payload.meters must be an array")
			return
		}
	}
	if metersRaw, exists := payload["meters"]; exists {
		meters, ok := arrayValues(metersRaw)
		if !checker.require(ok, "payload.meters must be an array") {
			return
		}
		for _, raw := range meters {
			record, ok := plainRecord(raw)
			if !ok {
				checker.fail("meter must be a plain record")
				return
			}
			meterIDRaw, exists := lookupField(record, "meter_id")
			if !exists {
				checker.fail("meter.meter_id is required and must be a nonblank string")
				return
			}
			if _, ok := checker.text(meterIDRaw, "meter.meter_id"); !ok {
				return
			}
			for _, field := range []string{"consumed_units", "credited_units", "balance"} {
				if value, exists := lookupField(record, field); exists {
					if _, ok := value.(bson.Decimal128); ok {
						checker.fail("meter." + field + " must be finite")
						return
					}
					if _, ok := numericFloat64(value); !ok {
						checker.fail("meter." + field + " must be finite")
						return
					}
				}
			}
		}
	}
}

func metadataHasKey(metadata map[string]any, key string) bool {
	_, exists := lookupField(metadata, key)
	return exists
}

func metadataString(metadata map[string]any, key string) bool {
	value, exists := lookupField(metadata, key)
	if !exists {
		return false
	}
	_, ok := value.(string)
	return ok
}

func metadataTimestampOrOccurred(metadata map[string]any, f contractFields) string {
	if value, exists := lookupField(metadata, "messageTimestamp"); exists {
		if text, ok := value.(string); ok && text != "" {
			return text
		}
	}
	if f.hasOccurred {
		return f.occurredAt.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

func rawEventKey(source, sourceEventID, eventType string) string {
	return encodeURIComponent(source) + ":" + encodeURIComponent(sourceEventID) + ":" + encodeURIComponent(eventType)
}

func raidConditionOutgoing(condition map[string]any) bool {
	if condition == nil {
		return false
	}
	fromValue, _ := lookupField(condition, "from_broadcaster_user_id")
	toValue, _ := lookupField(condition, "to_broadcaster_user_id")
	return isTruthy(fromValue) && !isTruthy(toValue)
}

func isTruthy(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != ""
	case int:
		return typed != 0
	case int8:
		return typed != 0
	case int16:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case uint:
		return typed != 0
	case uint8:
		return typed != 0
	case uint16:
		return typed != 0
	case uint32:
		return typed != 0
	case uint64:
		return typed != 0
	case float32:
		return typed != 0 && !math.IsNaN(float64(typed))
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	default:
		return true
	}
}

func valuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch a.(type) {
	case string:
		left, leftOK := a.(string)
		right, rightOK := b.(string)
		return leftOK && rightOK && left == right
	case bool:
		left, leftOK := a.(bool)
		right, rightOK := b.(bool)
		return leftOK && rightOK && left == right
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		left, leftOK := numericFloat64(a)
		right, rightOK := numericFloat64(b)
		return leftOK && rightOK && left == right
	default:
		return false
	}
}

func validateInteractionPayload(original string, event map[string]any, occurredAt, receipt string) error {
	checker := &contractChecker{}
	if _, ok := InteractionEventTypes[original]; !ok {
		checker.fail("Invalid interaction event")
		return checker.err
	}
	kind := "prediction"
	if strings.HasPrefix(original, "channel.poll.") {
		kind = "poll"
	}
	ending := strings.HasSuffix(original, ".end")
	beginning := strings.HasSuffix(original, ".begin")
	statusText, _ := event["status"].(string)
	if ending {
		if kind == "poll" {
			if statusText != "completed" && statusText != "terminated" && statusText != "archived" {
				checker.fail("Invalid interaction status")
				return checker.err
			}
		} else if statusText != "resolved" && statusText != "canceled" {
			checker.fail("Invalid interaction status")
			return checker.err
		}
	}
	phase := "active"
	if ending {
		phase = statusText
	} else if strings.HasSuffix(original, ".lock") {
		phase = "locked"
	}
	rawField := "outcomes"
	maxChoices := 10
	if kind == "poll" {
		rawField = "choices"
		maxChoices = 5
	}
	choicesRaw, ok := arrayValues(event[rawField])
	if !ok || len(choicesRaw) < 2 || len(choicesRaw) > maxChoices {
		checker.fail("Invalid interaction choices")
		return checker.err
	}
	seen := make(map[string]bool, len(choicesRaw))
	choiceIDs := make([]string, 0, len(choicesRaw))
	for _, raw := range choicesRaw {
		choice, ok := plainRecord(raw)
		if !ok {
			checker.fail("Invalid interaction choice")
			return checker.err
		}
		var votes int64
		if kind == "poll" {
			value, exists := lookupField(choice, "votes")
			if !exists || value == nil {
				if beginning {
					votes = 0
				} else {
					checker.fail("Invalid interaction count")
					return checker.err
				}
			} else {
				parsed, ok := interactionCount(value)
				if !ok {
					checker.fail("Invalid interaction count")
					return checker.err
				}
				votes = parsed
			}
		} else {
			votes = 0
		}
		var channelPointsVotes int64
		if kind == "poll" {
			value, exists := lookupField(choice, "channel_points_votes")
			if !exists || value == nil {
				channelPointsVotes = 0
			} else {
				parsed, ok := interactionCount(value)
				if !ok {
					checker.fail("Invalid interaction count")
					return checker.err
				}
				channelPointsVotes = parsed
			}
			if channelPointsVotes > votes {
				checker.fail("Channel Points votes exceed total votes")
				return checker.err
			}
		}
		idValue, exists := lookupField(choice, "id")
		if !exists {
			checker.fail("Invalid interaction text")
			return checker.err
		}
		id, ok := liveText(idValue, 100)
		if !ok {
			checker.fail("Invalid interaction text")
			return checker.err
		}
		titleValue, exists := lookupField(choice, "title")
		if !exists {
			checker.fail("Invalid interaction text")
			return checker.err
		}
		if _, ok := liveText(titleValue, 200); !ok {
			checker.fail("Invalid interaction text")
			return checker.err
		}
		if kind == "prediction" {
			usersValue, exists := lookupField(choice, "users")
			if !exists || usersValue == nil {
				if !beginning {
					checker.fail("Invalid interaction count")
					return checker.err
				}
			} else if _, ok := interactionCount(usersValue); !ok {
				checker.fail("Invalid interaction count")
				return checker.err
			}
			pointsValue, exists := lookupField(choice, "channel_points")
			if !exists || pointsValue == nil {
				if !beginning {
					checker.fail("Invalid interaction count")
					return checker.err
				}
			} else if _, ok := interactionCount(pointsValue); !ok {
				checker.fail("Invalid interaction count")
				return checker.err
			}
		}
		if seen[id] {
			checker.fail("Duplicate interaction choices")
			return checker.err
		}
		seen[id] = true
		choiceIDs = append(choiceIDs, id)
	}
	if kind == "prediction" && phase == "resolved" {
		winnerRaw, exists := lookupField(event, "winning_outcome_id")
		if !exists {
			checker.fail("Invalid interaction text")
			return checker.err
		}
		winner, ok := liveText(winnerRaw, 100)
		if !ok {
			checker.fail("Invalid interaction text")
			return checker.err
		}
		found := false
		for _, id := range choiceIDs {
			if id == winner {
				found = true
				break
			}
		}
		if !found {
			checker.fail("Invalid winning outcome")
			return checker.err
		}
	}
	if phase == "locked" {
		if _, exists := event["locked_at"]; !exists {
			checker.fail("Invalid interaction timestamp")
			return checker.err
		}
		if err := validateLiveTime(event["locked_at"]); err != nil {
			return err
		}
	}
	for _, field := range []string{"id", "title"} {
		if _, exists := event[field]; !exists {
			checker.fail("Invalid interaction text")
			return checker.err
		}
	}
	if _, ok := liveText(event["id"], 100); !ok {
		checker.fail("Invalid interaction text")
		return checker.err
	}
	if _, ok := liveText(event["title"], 200); !ok {
		checker.fail("Invalid interaction text")
		return checker.err
	}
	if _, exists := event["started_at"]; !exists {
		checker.fail("Invalid interaction timestamp")
		return checker.err
	}
	if err := validateLiveTime(event["started_at"]); err != nil {
		return err
	}
	terminal := phase != "active" && phase != "locked"
	if !terminal && phase != "locked" {
		deadlineField := "locks_at"
		if kind == "poll" {
			deadlineField = "ends_at"
		}
		if _, exists := event[deadlineField]; !exists {
			checker.fail("Invalid interaction timestamp")
			return checker.err
		}
		if err := validateLiveTime(event[deadlineField]); err != nil {
			return err
		}
	}
	if ending {
		if _, exists := event["ended_at"]; !exists {
			checker.fail("Invalid interaction timestamp")
			return checker.err
		}
		if err := validateLiveTime(event["ended_at"]); err != nil {
			return err
		}
	}
	if err := validateLiveTime(occurredAt); err != nil {
		return err
	}
	if utf8.RuneCountInString(receipt) > 200 {
		checker.fail("Invalid interaction text")
		return checker.err
	}
	return nil
}

func interactionCount(value any) (int64, bool) {
	count, ok := numericInt64(value)
	if !ok || count < 0 || count > maxSafeJSONInteger {
		return 0, false
	}
	return count, true
}

func validateHypeTrainPayload(original string, event map[string]any, occurredAt string) error {
	checker := &contractChecker{}
	if _, ok := HypeTrainEventTypes[original]; !ok {
		checker.fail("Invalid hype train event")
		return checker.err
	}
	ended := original == "channel.hype_train.end"
	topRaw, _ := lookupField(event, "top_contributions")
	contributions, err := liveList(topRaw)
	if err != nil {
		checker.fail(err.Error())
		return checker.err
	}
	limit := len(contributions)
	if limit > 10 {
		limit = 10
	}
	for index := 0; index < limit; index++ {
		record, ok := plainRecord(contributions[index])
		if !ok {
			record = map[string]any{}
		}
		_, _ = liveUser(record, "user")
		_, err := liveOptionalCount(record["total"])
		if err != nil {
			checker.fail(err.Error())
			return checker.err
		}
	}
	if _, err := liveOptionalCount(event["all_time_high_level"]); err != nil {
		checker.fail(err.Error())
		return checker.err
	}
	idRaw, exists := event["id"]
	if !exists {
		checker.fail("Invalid live event text")
		return checker.err
	}
	if _, ok := liveText(idRaw, 100); !ok {
		checker.fail("Invalid live event text")
		return checker.err
	}
	levelRaw, exists := event["level"]
	if !exists {
		checker.fail("Invalid live event count")
		return checker.err
	}
	if _, ok := liveCount(levelRaw); !ok {
		checker.fail("Invalid live event count")
		return checker.err
	}
	totalRaw, exists := event["total"]
	if !exists {
		checker.fail("Invalid live event count")
		return checker.err
	}
	if _, ok := liveCount(totalRaw); !ok {
		checker.fail("Invalid live event count")
		return checker.err
	}
	if !ended {
		if _, exists := event["progress"]; exists {
			if _, err := liveOptionalCount(event["progress"]); err != nil {
				checker.fail(err.Error())
				return checker.err
			}
		}
		if _, exists := event["goal"]; exists {
			if _, err := liveOptionalCount(event["goal"]); err != nil {
				checker.fail(err.Error())
				return checker.err
			}
		}
	}
	if _, exists := event["started_at"]; !exists {
		checker.fail("Invalid live event timestamp")
		return checker.err
	}
	if err := validateLiveTime(event["started_at"]); err != nil {
		checker.fail(err.Error())
		return checker.err
	}
	if !ended {
		if value, exists := event["expires_at"]; exists {
			if err := validateLiveOptionalTime(value); err != nil {
				checker.fail(err.Error())
				return checker.err
			}
		}
	} else {
		endedAtValue, exists := event["ended_at"]
		if exists && endedAtValue != nil && endedAtValue != "" {
			if err := validateLiveOptionalTime(endedAtValue); err != nil {
				checker.fail(err.Error())
				return checker.err
			}
		} else if err := validateLiveTime(occurredAt); err != nil {
			checker.fail(err.Error())
			return checker.err
		}
		if value, exists := event["cooldown_ends_at"]; exists {
			if err := validateLiveOptionalTime(value); err != nil {
				checker.fail(err.Error())
				return checker.err
			}
		}
	}
	sharedRaw, _ := lookupField(event, "shared_train_participants")
	participants, err := liveList(sharedRaw)
	if err != nil {
		checker.fail(err.Error())
		return checker.err
	}
	participantLimit := len(participants)
	if participantLimit > 10 {
		participantLimit = 10
	}
	for index := 0; index < participantLimit; index++ {
		record, ok := plainRecord(participants[index])
		if !ok {
			record = map[string]any{}
		}
		liveUser(record, "broadcaster_user")
	}
	return nil
}

func validateAdBreakPayload(event map[string]any) error {
	if _, exists := event["started_at"]; !exists {
		return &ContractError{Reason: "Invalid live event timestamp"}
	}
	if err := validateLiveTime(event["started_at"]); err != nil {
		return err
	}
	if _, exists := event["duration_seconds"]; !exists {
		return &ContractError{Reason: "Invalid live event count"}
	}
	if _, ok := liveCount(event["duration_seconds"]); !ok {
		return &ContractError{Reason: "Invalid live event count"}
	}
	return nil
}

func validateTwitchGoalPayload(original string, event map[string]any) error {
	if _, ok := TwitchGoalEventTypes[original]; !ok {
		return &ContractError{Reason: "Invalid Twitch goal event"}
	}
	kind := "progress"
	if original == "channel.goal.end" {
		kind = "end"
	} else if original == "channel.goal.begin" {
		kind = "begin"
	}
	idRaw, exists := event["id"]
	if !exists {
		return &ContractError{Reason: "Invalid Twitch goal id"}
	}
	idText, ok := idRaw.(string)
	if !ok || !twitchGoalIDPattern.MatchString(idText) {
		return &ContractError{Reason: "Invalid Twitch goal id"}
	}
	typeRaw, exists := event["type"]
	if !exists {
		return &ContractError{Reason: "Unknown Twitch goal type"}
	}
	typeText := typeRaw
	if typeRaw == "follower" {
		typeText = "follow"
	}
	validType := false
	switch typeText {
	case "follow", "subscription", "subscription_count", "new_subscription", "new_subscription_count", "new_bit", "new_cheerer":
		validType = true
	}
	if !validType {
		return &ContractError{Reason: "Unknown Twitch goal type"}
	}
	if value, exists := event["current_amount"]; !exists {
		return &ContractError{Reason: "Invalid Twitch goal amount"}
	} else if _, ok := liveCount(value); !ok {
		return &ContractError{Reason: "Invalid Twitch goal amount"}
	}
	if value, exists := event["target_amount"]; !exists {
		return &ContractError{Reason: "Invalid Twitch goal amount"}
	} else if _, ok := liveCount(value); !ok {
		return &ContractError{Reason: "Invalid Twitch goal amount"}
	}
	if _, exists := event["started_at"]; !exists {
		return &ContractError{Reason: "Invalid Twitch goal time"}
	}
	if err := validateLiveTime(event["started_at"]); err != nil {
		return err
	}
	if kind == "end" {
		if value, exists := event["ended_at"]; exists && value != nil && value != "" {
			if err := validateLiveTime(value); err != nil {
				return err
			}
		}
	}
	return nil
}

func liveText(value any, max int) (string, bool) {
	text, ok := value.(string)
	if !ok || wire.TrimSpace(text) == "" || utf8.RuneCountInString(text) > max {
		return "", false
	}
	return text, true
}

func liveCount(value any) (int64, bool) {
	normalized := value
	if text, ok := value.(string); ok && digitsPattern.MatchString(text) {
		var parsed int64
		for i := 0; i < len(text); i++ {
			parsed = parsed*10 + int64(text[i]-'0')
		}
		normalized = parsed
	}
	count, ok := numericInt64(normalized)
	if !ok || count < 0 || count > maxSafeJSONInteger {
		return 0, false
	}
	return count, true
}

func liveOptionalCount(value any) (*int64, error) {
	if value == nil {
		return nil, nil
	}
	if text, ok := value.(string); ok && text == "" {
		return nil, nil
	}
	count, ok := liveCount(value)
	if !ok {
		return nil, &ContractError{Reason: "Invalid live event count"}
	}
	return &count, nil
}

func liveList(value any) ([]any, error) {
	if value == nil {
		return nil, nil
	}
	if record, ok := plainRecord(value); ok {
		_ = record
		return []any{value}, nil
	}
	if array, ok := arrayValues(value); ok {
		return array, nil
	}
	return []any{value}, nil
}

func liveUser(record map[string]any, prefix string) (string, bool) {
	idRaw, _ := lookupField(record, prefix+"_id")
	loginRaw, _ := lookupField(record, prefix+"_login")
	_, idOK := liveText(idRaw, 64)
	login, loginOK := liveText(loginRaw, 64)
	if !idOK || !loginOK {
		return "", false
	}
	return login, true
}

func validateLiveOptionalTime(value any) error {
	if value == nil {
		return nil
	}
	if text, ok := value.(string); ok && text == "" {
		return nil
	}
	return validateLiveTime(value)
}

func validateLiveTime(value any) error {
	text, ok := liveText(value, 40)
	if !ok || !liveTimestampPattern.MatchString(text) {
		return &ContractError{Reason: "Invalid live event timestamp"}
	}
	if _, err := time.Parse(time.RFC3339Nano, text); err != nil {
		return &ContractError{Reason: "Invalid live event timestamp"}
	}
	return nil
}

// GetTwitchPayload validates the envelope and returns its Twitch payload.
func GetTwitchPayload(event Envelope) (bson.M, error) {
	if err := ValidateDomainEventContract(event, ContractModeRetained); err != nil {
		return nil, err
	}
	if event.Source != "twitch-eventsub" && event.Source != "twitch-eventsub-test" {
		return nil, &ContractError{Reason: "expected a Twitch event"}
	}
	return event.Payload, nil
}

// GetPolarBillingPayload validates the envelope and returns a mapped Polar
// billing payload.
func GetPolarBillingPayload(event Envelope) (bson.M, error) {
	if err := ValidateDomainEventContract(event, ContractModeRetained); err != nil {
		return nil, err
	}
	if event.Source != "polar-webhook" {
		return nil, &ContractError{Reason: "expected a mapped Polar billing event"}
	}
	mapped := false
	for _, typeName := range polarDomainEventTypes {
		if event.Type == typeName {
			mapped = true
			break
		}
	}
	if !mapped {
		return nil, &ContractError{Reason: "expected a mapped Polar billing event"}
	}
	return event.Payload, nil
}
