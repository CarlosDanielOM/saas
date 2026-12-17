package eventsub

import (
	"sort"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

// RaidDirection tells whether a channel.raid condition listens to raids
// received by the channel (incoming, to_broadcaster_user_id) or sent by it
// (outgoing, from_broadcaster_user_id).
type RaidDirection string

const (
	RaidIncoming RaidDirection = "incoming"
	RaidOutgoing RaidDirection = "outgoing"

	OutgoingRaidEvent = "channel.raid.outgoing"
)

// IsRaidEvent reports whether type is an incoming or outgoing raid topic.
func IsRaidEvent(typ string) bool {
	return typ == "channel.raid" || typ == OutgoingRaidEvent
}

// RaidDirection resolves the raid direction of a condition. Outgoing requires
// a populated from_broadcaster_user_id and no to_broadcaster_user_id.
func RaidDirectionOf(condition map[string]any) RaidDirection {
	if jsTruthy(condition["from_broadcaster_user_id"]) && !jsTruthy(condition["to_broadcaster_user_id"]) {
		return RaidOutgoing
	}
	return RaidIncoming
}

// RaidConfigType maps an outgoing channel.raid subscription to its stored
// public type channel.raid.outgoing; incoming and non-raid types are unchanged.
func RaidConfigType(typ string, condition map[string]any) string {
	if typ == "channel.raid" && RaidDirectionOf(condition) == RaidOutgoing {
		return OutgoingRaidEvent
	}
	return typ
}

// RaidCondition builds the minimal condition for one direction.
func RaidCondition(channelID string, direction RaidDirection) map[string]any {
	if direction == RaidOutgoing {
		return map[string]any{"from_broadcaster_user_id": channelID}
	}
	return map[string]any{"to_broadcaster_user_id": channelID}
}

// BuildExpectedEventsubCondition replaces the channel template value in a
// subscription condition while preserving bot/moderator identities.
func BuildExpectedEventsubCondition(subscription SubscriptionType, channelID string) map[string]any {
	condition := make(map[string]any, len(subscription.Condition)+1)
	for key, value := range subscription.Condition {
		condition[key] = value
	}
	if subscription.Type == "channel.raid" {
		if jsTruthy(condition["from_broadcaster_user_id"]) {
			delete(condition, "to_broadcaster_user_id")
			condition["from_broadcaster_user_id"] = channelID
		} else {
			delete(condition, "from_broadcaster_user_id")
			condition["to_broadcaster_user_id"] = channelID
		}
	} else if subscription.Type == "user.update" {
		condition["user_id"] = channelID
	} else {
		condition["broadcaster_user_id"] = channelID
	}
	return condition
}

// SerializeCondition mirrors serializeCondition: drop top-level empty/null
// values, recursively sort object keys and JSON-stringify without HTML
// escaping. Multibyte values stay byte-exact UTF-8.
func SerializeCondition(condition map[string]any) string {
	populated := make(map[string]any, len(condition))
	for key, value := range condition {
		if value == nil {
			continue
		}
		if text, ok := value.(string); ok && text == "" {
			continue
		}
		populated[key] = deepSortValue(value)
	}
	encoded, err := encodeJSONNoEscape(populated)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// StableCondition is the reconciliation stable condition serialization.
func StableCondition(condition map[string]any) string {
	return SerializeCondition(condition)
}

// SubscriptionKey identifies a subscription by type, version and stable
// condition.
func SubscriptionKey(typ, version string, condition map[string]any) string {
	return typ + ":" + version + ":" + StableCondition(condition)
}

// ResolveRemoteChannelID extracts the channel a remote subscription belongs
// to using the exact baseline precedence.
func ResolveRemoteChannelID(remote RemoteSubscription) string {
	condition := remote.Condition
	for _, key := range []string{
		"broadcaster_user_id",
		"to_broadcaster_user_id",
		"from_broadcaster_user_id",
		"user_id",
	} {
		if value := jsStringValue(condition[key]); value != "" {
			return value
		}
	}
	return ""
}

// ConditionFromValue converts a BSON/JSON value into a condition map.
func ConditionFromValue(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		if typed == nil {
			return map[string]any{}
		}
		return typed
	case bson.M:
		if typed == nil {
			return map[string]any{}
		}
		return map[string]any(typed)
	case map[string]string:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = item
		}
		return out
	default:
		return map[string]any{}
	}
}

// stable condition sorting uses the same ascending key order as the baseline
// sort. Go's encoding/json sorts map keys deterministically; this helper also
// makes key normalization explicit for tests.
func sortedKeys(input map[string]any) []string {
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func conditionString(condition map[string]any, key string) string {
	return jsStringValue(condition[key])
}

// conditionContainsEmpty reports whether a serialized condition has no
// populated fields beyond the baseline empty object.
func conditionIsEmpty(condition map[string]any) bool {
	return wire.TrimSpace(SerializeCondition(condition)) == "{}"
}
