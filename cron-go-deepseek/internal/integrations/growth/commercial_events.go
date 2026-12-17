package growth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"
)

// Commercial event wire contract for the private dima-growth engine's
// POST /v1/commercial/events (GROWTH_BUSINESS_KEY). Closed variants with a
// strict whitelist serializer mirroring commercial_events.ts. Only pseudonymous
// HMAC refs leave the process; raw identifiers and user text never do.

var commercialTypes = []string{"subscription_paid", "subscription_state", "pack_paid", "usage", "grant", "debit"}
var commercialPlans = []string{"free", "premium", "pro", "unknown"}
var commercialPaidPlans = []string{"premium", "pro"}
var commercialCadences = []string{"monthly", "yearly"}
var commercialSubscriptionStatuses = []string{"trialing", "active", "past_due", "canceling", "ended"}
var commercialUsageFeatures = []string{"tts", "ai", "moderation", "clips", "other"}
var commercialGrantKinds = []string{"pack", "plan", "other"}

const (
	commercialMaxAmountCents  int64 = 1_000_000_000
	commercialMaxCredits      int64 = 1_000_000_000_000
	commercialMaxCostNanos    int64 = 100_000_000_000_000
	commercialMaxBatchEvents        = 100
	commercialMaxBatchBytes         = 64 * 1024
	commercialMaxPartLength         = 1024
	commercialMaxReceiptParts       = 64
)

type commercialValidationError struct {
	Field   string
	Message string
}

func (e *commercialValidationError) Error() string { return e.Field + ": " + e.Message }

func commercialFail(field, message string) error {
	return &commercialValidationError{Field: field, Message: message}
}

func commercialIntIn(field string, v any, min, max int64) (int64, error) {
	n, ok := wireIntIn(v, min, max)
	if !ok {
		return 0, commercialFail(field, wireIntRangeMessage(min, max))
	}
	return n, nil
}

func commercialTimestamp(field string, v any) (string, error) {
	switch timestamp := v.(type) {
	case time.Time:
		return formatWireTimestamp(timestamp), nil
	case *time.Time:
		if timestamp == nil {
			return "", commercialFail(field, "must be an RFC 3339 timestamp")
		}
		return formatWireTimestamp(*timestamp), nil
	case string:
		if parsed, ok := parseWireTimestampString(timestamp); ok {
			return parsed, nil
		}
	}
	return "", commercialFail(field, "must be an RFC 3339 timestamp")
}

type commercialFieldSpec struct {
	required []string
	optional []string
}

var commercialSpecs = map[string]commercialFieldSpec{
	"subscription_paid":  {required: []string{"subscription_ref", "cadence"}, optional: []string{"amount_cents", "period_end"}},
	"subscription_state": {required: []string{"subscription_ref", "status", "cadence"}, optional: []string{"period_end", "amount_cents"}},
	"pack_paid":          {optional: []string{"amount_cents", "credits"}},
	"usage":              {required: []string{"feature", "credits"}, optional: []string{"cost_nanos"}},
	"grant":              {required: []string{"credits", "kind"}},
	"debit":              {required: []string{"credits"}},
}

var commercialKnownFields = func() map[string]bool {
	out := map[string]bool{}
	for _, spec := range commercialSpecs {
		for _, k := range spec.required {
			out[k] = true
		}
		for _, k := range spec.optional {
			out[k] = true
		}
	}
	return out
}()

type commercialSerializedEvent struct {
	fields []commercialEventField
}

type commercialEventField = wireField

func (e commercialSerializedEvent) Get(key string) (any, bool) {
	for _, field := range e.fields {
		if field.key == key {
			return field.value, true
		}
	}
	return nil, false
}

func (e commercialSerializedEvent) Type() string {
	s, _ := e.StringField("type")
	return s
}

func (e commercialSerializedEvent) StringField(key string) (string, bool) {
	v, ok := e.Get(key)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func (e commercialSerializedEvent) MarshalJSON() ([]byte, error) {
	return marshalWireFields(e.fields)
}

func (e commercialSerializedEvent) Body() (string, error) {
	return wireBody(e.fields)
}

// commercialSerializeEvent validates one commercial event map and returns only
// whitelisted wire fields in fixed order. Errors never echo submitted values.
func commercialSerializeEvent(input any) (commercialSerializedEvent, error) {
	e, ok := input.(map[string]any)
	if !ok || e == nil {
		return commercialSerializedEvent{}, commercialFail("event", "must be an object")
	}
	typeValue, ok := e["type"].(string)
	if !ok || !containsString(commercialTypes, typeValue) {
		return commercialSerializedEvent{}, commercialFail("type", "unknown commercial event type")
	}
	eventType := typeValue
	eventID, ok := e["event_id"].(string)
	if !ok || !growthHex(eventID, 32) {
		return commercialSerializedEvent{}, commercialFail("event_id", "must be 32 lowercase hex characters")
	}
	creatorRef, ok := e["creator_ref"].(string)
	if !ok || !growthHex(creatorRef, 64) {
		return commercialSerializedEvent{}, commercialFail("creator_ref", "must be 64 lowercase hex characters")
	}
	spec := commercialSpecs[eventType]
	allowed := map[string]bool{"type": true, "event_id": true, "occurred_at": true, "creator_ref": true, "plan": true}
	for _, k := range spec.required {
		allowed[k] = true
	}
	for _, k := range spec.optional {
		allowed[k] = true
	}
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] {
			field := "event"
			if commercialKnownFields[k] {
				field = k
			}
			return commercialSerializedEvent{}, commercialFail(field, "not allowed for type "+eventType)
		}
	}
	planValue, planOK := e["plan"].(string)
	if eventType == "subscription_paid" || eventType == "subscription_state" {
		if !planOK || !containsString(commercialPaidPlans, planValue) {
			return commercialSerializedEvent{}, commercialFail("plan", "invalid plan for this type")
		}
	} else if !planOK || !containsString(commercialPlans, planValue) {
		return commercialSerializedEvent{}, commercialFail("plan", "invalid plan for this type")
	}
	present := func(k string) bool {
		_, ok := e[k]
		return ok
	}
	for _, k := range spec.required {
		if !present(k) {
			return commercialSerializedEvent{}, commercialFail(k, "required for type "+eventType)
		}
	}
	occurredAt, err := commercialTimestamp("occurred_at", e["occurred_at"])
	if err != nil {
		return commercialSerializedEvent{}, err
	}
	out := commercialSerializedEvent{fields: make([]commercialEventField, 0, 5+len(spec.required)+len(spec.optional))}
	out.fields = append(out.fields,
		commercialEventField{key: "event_id", value: eventID},
		commercialEventField{key: "occurred_at", value: occurredAt},
		commercialEventField{key: "type", value: eventType},
		commercialEventField{key: "creator_ref", value: creatorRef},
		commercialEventField{key: "plan", value: planValue},
	)
	allFields := make([]string, 0, len(spec.required)+len(spec.optional))
	allFields = append(allFields, spec.required...)
	allFields = append(allFields, spec.optional...)
	for _, k := range allFields {
		v, ok := e[k]
		if !ok {
			continue
		}
		switch k {
		case "subscription_ref":
			s, ok := v.(string)
			if !ok || !growthHex(s, 64) {
				return commercialSerializedEvent{}, commercialFail(k, "must be 64 lowercase hex characters")
			}
		case "cadence":
			s, ok := v.(string)
			if !ok || !containsString(commercialCadences, s) {
				return commercialSerializedEvent{}, commercialFail(k, "must be monthly or yearly")
			}
		case "status":
			s, ok := v.(string)
			if !ok || !containsString(commercialSubscriptionStatuses, s) {
				return commercialSerializedEvent{}, commercialFail(k, "unknown subscription status")
			}
		case "feature":
			s, ok := v.(string)
			if !ok || !containsString(commercialUsageFeatures, s) {
				return commercialSerializedEvent{}, commercialFail(k, "unknown feature")
			}
		case "kind":
			s, ok := v.(string)
			if !ok || !containsString(commercialGrantKinds, s) {
				return commercialSerializedEvent{}, commercialFail(k, "must be pack, plan or other")
			}
		case "amount_cents":
			n, err := commercialIntIn(k, v, 1, commercialMaxAmountCents)
			if err != nil {
				return commercialSerializedEvent{}, err
			}
			v = n
		case "period_end":
			s, err := commercialTimestamp(k, v)
			if err != nil {
				return commercialSerializedEvent{}, err
			}
			v = s
		case "credits":
			min := int64(1)
			if eventType == "usage" {
				min = 0
			}
			n, err := commercialIntIn(k, v, min, commercialMaxCredits)
			if err != nil {
				return commercialSerializedEvent{}, err
			}
			v = n
		case "cost_nanos":
			n, err := commercialIntIn(k, v, 0, commercialMaxCostNanos)
			if err != nil {
				return commercialSerializedEvent{}, err
			}
			v = n
		}
		out.fields = append(out.fields, commercialEventField{key: k, value: v})
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Pseudonymous refs and event IDs.

type commercialIDs struct {
	key    []byte
	growth *GrowthIDs
}

func commercialPart(field string, v string) (string, error) {
	if !utf8.ValidString(v) || v == "" || utf8.RuneCountInString(v) > commercialMaxPartLength {
		return "", commercialFail(field, "must be a well-formed string of 1 to 1024 characters")
	}
	return v, nil
}

func (ids *commercialIDs) mac(domain string, parts []string) string {
	prefix := "dima-growth/v1/commercial/" + domain
	framed := make([]*string, 0, len(parts)+1)
	framed = append(framed, &prefix)
	for i := range parts {
		framed = append(framed, &parts[i])
	}
	mac := hmac.New(sha256.New, ids.key)
	mac.Write(growthFrame(framed))
	return hex.EncodeToString(mac.Sum(nil))
}

func commercialNewIDs(hmacKey string) (*commercialIDs, error) {
	if len([]byte(hmacKey)) < minHMACKeyBytes {
		return nil, commercialFail("hmacKey", "must be at least 32 bytes")
	}
	growth, err := NewGrowthIDs(hmacKey)
	if err != nil {
		return nil, commercialFail("hmacKey", "must be at least 32 bytes")
	}
	return &commercialIDs{key: []byte(hmacKey), growth: growth}, nil
}

func (ids *commercialIDs) creatorRef(ownerID string) (string, error) {
	return ids.growth.CreatorRef(ownerID)
}

func (ids *commercialIDs) subscriptionRef(subscriptionID string) (string, error) {
	part, err := commercialPart("subscriptionId", subscriptionID)
	if err != nil {
		return "", err
	}
	return ids.mac("subscription", []string{"polar", part}), nil
}

func (ids *commercialIDs) eventID(eventType, source string, parts []string) (string, error) {
	if !containsString(commercialTypes, eventType) {
		return "", commercialFail("type", "unknown commercial event type")
	}
	if source != "polar" && source != "usage" {
		return "", commercialFail("source", "unknown source")
	}
	if len(parts) == 0 {
		return "", commercialFail("receipt", "required")
	}
	framed := make([]string, 0, 2+len(parts))
	framed = append(framed, eventType, source)
	for i, raw := range parts {
		part, err := commercialPart("receipt["+strconv.Itoa(i)+"]", raw)
		if err != nil {
			return "", err
		}
		framed = append(framed, part)
	}
	return ids.mac("event", framed)[:32], nil
}

func commercialInt64(v int64) *int64 { return &v }

func commercialString(v string) *string { return &v }
