package goals

import (
	"errors"
	"regexp"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

var (
	customGoalChannelPattern = regexp.MustCompile(`^\d{1,30}$`)
	customGoalItemPattern    = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)
)

// CustomGoalContribution is the input to the goals-custom producer.
type CustomGoalContribution struct {
	ChannelID       string
	ReceiptIdentity string
	ItemKey         string
	Quantity        int64
	OccurredAt      time.Time
}

// CustomGoalSubject is the provider-owned identity on a normalized envelope.
type CustomGoalSubject struct {
	Provider string
	Kind     string
	ID       string
}

// NormalizedCustomGoalEvent is the normalized goals-custom domain event.
type NormalizedCustomGoalEvent struct {
	Source        string
	SourceEventID string
	Type          string
	Topic         string
	SchemaVersion int
	ChannelID     string
	Subject       CustomGoalSubject
	OccurredAt    time.Time
	Payload       bson.M
	Metadata      bson.M
}

// NormalizeCustomGoalContribution ports customGoalProducer.normalize.
// Receipt identities are bounded to 1000 UTF-8 bytes and must be valid UTF-8.
func NormalizeCustomGoalContribution(input CustomGoalContribution) (*NormalizedCustomGoalEvent, error) {
	if !customGoalChannelPattern.MatchString(input.ChannelID) ||
		input.ReceiptIdentity == "" ||
		!utf8.ValidString(input.ReceiptIdentity) ||
		len(input.ReceiptIdentity) > 1000 ||
		!customGoalItemPattern.MatchString(input.ItemKey) ||
		input.Quantity < 1 ||
		input.Quantity > 1_000_000_000 ||
		input.OccurredAt.IsZero() {
		return nil, goalError("invalid", "Invalid custom goal contribution")
	}
	sourceEventID := jsonArrayHash(input.ChannelID, input.ReceiptIdentity)
	return &NormalizedCustomGoalEvent{
		Source:        "goals-custom",
		SourceEventID: sourceEventID,
		Type:          "goal.item.added",
		Topic:         "domain",
		SchemaVersion: 1,
		ChannelID:     input.ChannelID,
		Subject: CustomGoalSubject{
			Provider: "goals-custom",
			Kind:     "streaming-account",
			ID:       input.ChannelID,
		},
		OccurredAt: input.OccurredAt,
		Payload: bson.M{
			"itemKey":  input.ItemKey,
			"quantity": float64(input.Quantity),
		},
		Metadata: bson.M{},
	}, nil
}

// CustomGoalEventKey returns the journal eventKey for a normalized contribution.
func CustomGoalEventKey(normalized *NormalizedCustomGoalEvent) (string, error) {
	if normalized == nil || normalized.Source == "" || normalized.SourceEventID == "" || normalized.Type == "" {
		return "", goalError("invalid", "Invalid custom goal contribution")
	}
	return wire.EncodeURIComponent(normalized.Source) + ":" +
		wire.EncodeURIComponent(normalized.SourceEventID) + ":" +
		wire.EncodeURIComponent(normalized.Type), nil
}

func customReceiptID(channelID, eventKey string) string {
	return jsonArrayHash(channelID, eventKey)
}

func customFingerprint(itemKey string, quantity int64) string {
	return jsonArrayHash(itemKey, quantity)
}

// CustomGoalReceiptConflictError is the baseline conflict assertion error.
func customGoalReceiptConflict() error {
	return goalError("conflict", "Custom goal receipt was already used with a different item or quantity", 409)
}

var errCustomReceiptInvalidTimestamps = errors.New("Custom goal receipt has invalid timestamps")
