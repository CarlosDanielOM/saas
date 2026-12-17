// Package announcements implements the durable chat-announcements-v1 and
// account-health-notifications-v1 domain event consumers.
package announcements

import (
	"context"
	"math"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	sourceTwitchEventsub     = "twitch-eventsub"
	sourceTwitchEventsubTest = "twitch-eventsub-test"
)

// EventsubConfig is the channel configuration for a Twitch EventSub alert type.
type EventsubConfig struct {
	ID                 string
	Enabled            bool
	Message            string
	Type               string
	CheerTiers         []any
	TodayFollows       bool
	WatchStreakEnabled *bool
	ModiversaryMessage string
	ModiversaryEnabled *bool
	Raw                bson.M
}

// StreamerState holds the account flags relevant to chat and health alerts.
type StreamerState = twitch.AnnouncementState

// SendContext carries AST evaluation and provenance context for chat delivery.
// A nil SendContext sends plain text without AST parsing.
type SendContext struct {
	ChannelID        string
	Effect           *ast.Effect
	EventData        bson.M
	EventsubData     bson.M
	Argument         string
	HasArgument      bool
	LiteralArguments bool
	Variables        map[string]string
	Origin           string
	Actor            *ast.ActivityActor
}

// SendResult describes the outcome of sending a chat message (and any AST
// references attached to it).
type SendResult struct {
	Error     bool
	Message   string
	Type      string
	Status    int
	IsSent    bool
	MessageID string
	Sent      int
}

// Dependencies supplies storage, Twitch, defense, and delivery operations for
// chat announcements and account-health notifications.
type Dependencies interface {
	GetStreamer(ctx context.Context, channelID string) (*StreamerState, error)
	GetEventsubConfig(ctx context.Context, channelID, originalEventType string) (*EventsubConfig, error)
	GetBitsRules(ctx context.Context, channelID string, config *EventsubConfig) ([]BitsRule, error)
	ShouldSkipLegacyBits(ctx context.Context, event domain.Event, originalEventType string) (bool, error)
	IncrementFollowCount(ctx context.Context, channelID, eventKey string) (int64, error)
	ShouldSuppressFollowAlerts(ctx context.Context, channelID, eventID string) (bool, error)
	SendMessage(ctx context.Context, channelID, message string, sendCtx *SendContext) (SendResult, error)
	HasCommands(ctx context.Context, channelID string) (bool, error)
	GetLanguage(ctx context.Context, channelID string) (string, error)
	HasNewerLifecycleEvent(ctx context.Context, event domain.Event) (bool, error)
	RecordAlert(source AlertSource, decision AlertDecision)
}

func isSupportedEventType(eventType string) bool {
	switch eventType {
	case "channel.chat.notification",
		"channel.bits.received",
		"channel.follow.received",
		"channel.subscription.received",
		"channel.subscription.gifted",
		"channel.subscription.ended",
		"stream.started",
		"stream.ended":
		return true
	}
	return false
}

func payloadEvent(event domain.Event) bson.M {
	if raw := doc.Map(event.Payload, "event"); raw != nil {
		return raw
	}
	return bson.M{}
}

func originalEventType(event domain.Event) string {
	if original := doc.Trimmed(event.Metadata, "originalEventType"); original != "" {
		return original
	}
	switch event.Type {
	case "channel.bits.received":
		return CanonicalBitsEventType
	case "channel.follow.received":
		return "channel.follow"
	case "channel.subscription.received":
		return "channel.subscribe"
	case "channel.subscription.gifted":
		return "channel.subscription.gift"
	case "channel.subscription.ended":
		return "channel.subscription.end"
	case "channel.chat.notification":
		return "channel.chat.notification"
	case "stream.started":
		return "stream.online"
	default:
		return "stream.offline"
	}
}

// IsForeignSharedChatEvent reports whether a chat message or notice originated
// in another broadcaster's shared-chat channel.
func IsForeignSharedChatEvent(eventType string, rawEvent bson.M, receiverID string) bool {
	if eventType != "channel.chat.message" && eventType != "channel.chat.notification" {
		return false
	}
	if receiverID == "" {
		receiverID = doc.String(rawEvent, "broadcaster_user_id")
	}
	src := doc.String(rawEvent, "source_broadcaster_user_id")
	return src != "" && src != receiverID
}

func defaultConfig(eventType string) *EventsubConfig {
	t := true
	return &EventsubConfig{
		Enabled:            true,
		Message:            "",
		Type:               eventType,
		CheerTiers:         []any{},
		TodayFollows:       false,
		WatchStreakEnabled: &t,
		ModiversaryEnabled: &t,
		Raw: bson.M{
			"enabled":      true,
			"message":      "",
			"type":         eventType,
			"cheerTiers":   bson.A{},
			"todayFollows": false,
		},
	}
}

func boolPtr(v bool) *bool { return &v }

// jsNumber matches JavaScript Number(rawEvent[key]): a missing key yields NaN,
// matching Number(undefined), while present values follow doc.Number.
func jsNumber(m bson.M, key string) float64 {
	if m == nil {
		return math.NaN()
	}
	v, ok := m[key]
	if !ok {
		return math.NaN()
	}
	return doc.Number(v)
}

// jsString formats a scalar payload value the way JavaScript String(v) does.
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bson.Symbol:
		return string(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case bson.ObjectID:
		return x.Hex()
	}
	if n := doc.Number(v); !math.IsNaN(n) {
		return doc.FormatNumber(n)
	}
	return ""
}

// jsNullishString matches String(v ?? ”).
func jsNullishString(m bson.M, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if _, isNull := v.(bson.Null); isNull {
		return ""
	}
	if _, isUndef := v.(bson.Undefined); isUndef {
		return ""
	}
	return jsString(v)
}

// jsOrEmptyString matches String(v || ”).
func jsOrEmptyString(v any) string {
	if !doc.Truthy(v) {
		return ""
	}
	return jsString(v)
}

func firstTruthyString(values ...any) string {
	for _, v := range values {
		if doc.Truthy(v) {
			if s := jsString(v); s != "" {
				return s
			}
		}
	}
	return ""
}
