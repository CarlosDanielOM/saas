package growth

import (
	"sort"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxCount          = 1_000_000
	MaxTTSCharacters  = 1_000_000
	MaxOverlaySeconds = 86_400
	MaxStreamSeconds  = 604_800

	StreamObservedMaxAgeMs   = 10 * 60_000
	StreamObservedMaxSkewMs  = 2 * 60_000
	StreamObservedRepeatMs   = 10 * 60_000
	MaxObservedReceiptLength = 400
)

var (
	platforms            = []string{"twitch", "kick"}
	scopes               = []string{"authorized", "ecosystem"}
	sources              = []string{"direct", "referral", "search", "social", "email", "paid", "twitch", "kick", "docs", "partner", "other"}
	modules              = []string{"commands", "timers", "overlays", "triggers", "tts", "moderation", "alerts", "ai", "rewards", "sounds", "widgets", "analytics", "goals", "roulettes", "pets", "clips", "games"}
	eventTypes           = []string{"visit", "signup", "link", "module_used", "module_metric", "stream_ended", "stream_observed", "product_action", "registration_started", "account_authorized", "feature_configured", "dashboard_return"}
	productActions       = []string{"command_saved", "overlay_saved", "voice_selected", "editor_limit_reached", "credit_pack_purchased"}
	inputOrigins         = []string{"twitch", "kick", "creator_template", "dashboard", "unknown"}
	measurementSrcs      = []string{"provider", "cdom"}
	commandKinds         = []string{"custom", "built_in"}
	voiceTiers           = []string{"standard", "ai"}
	moderationActions    = []string{"ban", "timeout", "message_deleted", "attack_mitigated"}
	moderationReasons    = []string{"follow_bot", "spam", "ads", "self_promotion", "profanity", "insults", "scam", "raid", "rule", "other"}
	moderationInitiators = []string{"automatic", "manual"}
	botStates            = []string{"enabled", "disabled", "unknown"}
	creatorPlans         = []string{"free", "premium", "pro"}
	moderationOutcomes   = []string{"applied"}

	moduleMetrics = map[string][]string{
		"commands": {"created", "enabled"},
		"timers":   {"active"},
		"overlays": {"connected", "component", "active_seconds"},
		"triggers": {"activated", "actions"},
		"tts":      {"credits", "characters"},
		"ai":       {"requests", "credits", "tokens"},
		"pets":     {"sessions", "interactions", "active_seconds"},
		"alerts":   {"delivered"},
	}

	moduleFields = map[string]string{
		"command_kind": "commands", "tts_characters": "tts", "voice_tier": "tts", "input_origin": "tts",
		"measured_by": "tts", "credits_spent": "tts", "overlay_seconds": "overlays",
		"action": "moderation", "reason": "moderation", "initiator": "moderation", "outcome": "moderation",
	}
)

type fieldSpec struct {
	required []string
	optional []string
}

var eventAllowed = map[string]fieldSpec{
	"visit":                {required: []string{"anon_ref", "source"}, optional: []string{"campaign"}},
	"signup":               {required: []string{"creator_ref"}, optional: []string{"anon_ref"}},
	"link":                 {required: []string{"anon_ref", "creator_ref"}},
	"registration_started": {required: []string{"anon_ref"}},
	"dashboard_return":     {required: []string{"creator_ref"}},
	"account_authorized":   {required: []string{"creator_ref", "platform", "channel_ref", "account_role"}},
	"feature_configured":   {required: []string{"creator_ref", "platform", "channel_ref", "module"}},
	"product_action":       {required: []string{"creator_ref", "product_action"}},
	"module_used": {
		required: []string{"platform", "channel_ref", "scope", "module"},
		optional: []string{"creator_ref", "stream_ref", "count", "plan_at_use", "command_kind", "tts_characters", "voice_tier", "input_origin", "measured_by", "credits_spent", "overlay_seconds", "action", "reason", "initiator", "outcome"},
	},
	"module_metric": {
		required: []string{"platform", "channel_ref", "scope", "module", "metric", "value"},
		optional: []string{"creator_ref", "stream_ref"},
	},
	"stream_ended": {
		required: []string{"platform", "channel_ref", "stream_ref", "scope", "stream_seconds"},
		optional: []string{"creator_ref"},
	},
	"stream_observed": {
		required: []string{"platform", "creator_ref", "channel_ref", "stream_ref", "bot_state"},
		optional: []string{"plan_at_use"},
	},
}

var knownEventFields = func() map[string]bool {
	out := map[string]bool{}
	for _, spec := range eventAllowed {
		for _, k := range spec.required {
			out[k] = true
		}
		for _, k := range spec.optional {
			out[k] = true
		}
	}
	return out
}()

// Event is the loosely typed input accepted by SerializeEvent. Values arriving
// from producers use Go types and JSON-decoded numbers (float64/json.Number).
type Event map[string]any

// SerializedEvent holds only whitelisted wire fields in their fixed order.
type SerializedEvent struct {
	fields []eventField
}

type eventField = wireField

func (e SerializedEvent) List() []struct {
	Key   string
	Value any
} {
	out := make([]struct {
		Key   string
		Value any
	}, len(e.fields))
	for i, f := range e.fields {
		out[i] = struct {
			Key   string
			Value any
		}{Key: f.key, Value: f.value}
	}
	return out
}

// Get returns a whitelisted field.
func (e SerializedEvent) Get(key string) (any, bool) {
	for _, f := range e.fields {
		if f.key == key {
			return f.value, true
		}
	}
	return nil, false
}

// Map returns the whitelisted fields as a map.
func (e SerializedEvent) Map() map[string]any {
	out := make(map[string]any, len(e.fields))
	for _, f := range e.fields {
		out[f.key] = f.value
	}
	return out
}

// StringField returns a string field.
func (e SerializedEvent) StringField(key string) (string, bool) {
	v, ok := e.Get(key)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// Type returns the event type.
func (e SerializedEvent) Type() string {
	s, _ := e.StringField("type")
	return s
}

// EventID returns the event ID.
func (e SerializedEvent) EventID() string {
	s, _ := e.StringField("event_id")
	return s
}

// CreatorRef returns the whitelisted creator ref when present.
func (e SerializedEvent) CreatorRef() (string, bool) { return e.StringField("creator_ref") }

// AnonRef returns the whitelisted anonymous ref when present.
func (e SerializedEvent) AnonRef() (string, bool) { return e.StringField("anon_ref") }

// MarshalJSON writes fields in fixed insertion order (matching JS JSON.stringify).
func (e SerializedEvent) MarshalJSON() ([]byte, error) {
	return marshalWireFields(e.fields)
}

// Body returns the JSON body stored in the outbox.
func (e SerializedEvent) Body() (string, error) {
	return wireBody(e.fields)
}

// CountCodePoints counts Unicode code points and rejects invalid UTF-8.
// Native Go strings are UTF-8; lone UTF-16 surrogates cannot be represented.
func CountCodePoints(text string) (int, error) {
	if !utf8.ValidString(text) {
		return 0, validationFail("text", "must be a well-formed string")
	}
	return utf8.RuneCountInString(text), nil
}

func growthIsIgnorableMark(r rune) bool {
	return r == 0x034f || (r >= 0xfe00 && r <= 0xfe0f) || (r >= 0xe0100 && r <= 0xe01ef) || (r >= 0x180b && r <= 0x180f)
}

// IsValidCampaign mirrors isValidCampaign in events.ts.
func IsValidCampaign(value string) bool {
	if value == "" || !utf8.ValidString(value) || len([]byte(value)) > 192 {
		return false
	}
	runes := 0
	marks := 0
	prevSep := false
	prevBase := false
	for _, r := range value {
		runes++
		if runes > 64 {
			return false
		}
		switch {
		case r == '-' || r == '_':
			if runes == 1 || prevSep {
				return false
			}
			prevSep = true
			prevBase = false
			marks = 0
		case (unicode.IsLetter(r) && !unicode.IsUpper(r) && !unicode.IsTitle(r)) || unicode.Is(unicode.Nd, r):
			prevSep = false
			prevBase = true
			marks = 0
		case (unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r)) && !growthIsIgnorableMark(r):
			if !prevBase {
				return false
			}
			marks++
			if marks > 3 {
				return false
			}
		default:
			return false
		}
	}
	return !prevSep
}

func growthNormalizeOccurredAt(value any) (string, error) {
	switch v := value.(type) {
	case time.Time:
		return formatWireTimestamp(v), nil
	case string:
		if parsed, ok := parseWireTimestampString(v); ok {
			return parsed, nil
		}
	}
	return "", validationFail("occurred_at", "must be an RFC 3339 timestamp")
}

func growthValueString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// SerializeEvent strictly validates one event and returns only whitelisted wire
// fields in fixed order. Errors are GrowthValidationError and never echo values.
func SerializeEvent(input Event) (SerializedEvent, error) {
	if input == nil {
		return SerializedEvent{}, validationFail("event", "must be an object")
	}
	typeValue, ok := input["type"]
	if !ok {
		return SerializedEvent{}, validationFail("type", "unknown event type")
	}
	eventType, ok := typeValue.(string)
	if !ok || !containsString(eventTypes, eventType) {
		return SerializedEvent{}, validationFail("type", "unknown event type")
	}
	eventIDValue, ok := input["event_id"].(string)
	if !ok || !growthHex(eventIDValue, 32) {
		return SerializedEvent{}, validationFail("event_id", "must be 32 lowercase hex characters")
	}
	spec := eventAllowed[eventType]
	allowed := map[string]bool{"type": true, "event_id": true, "occurred_at": true}
	for _, k := range spec.required {
		allowed[k] = true
	}
	for _, k := range spec.optional {
		allowed[k] = true
	}
	keys := make([]string, 0, len(input))
	for k := range input {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] {
			field := "event"
			if knownEventFields[k] {
				field = k
			}
			return SerializedEvent{}, validationFail(field, "not allowed for type "+eventType)
		}
	}
	present := func(k string) bool {
		_, ok := input[k]
		return ok
	}
	for _, k := range spec.required {
		if !present(k) {
			return SerializedEvent{}, validationFail(k, "required for type "+eventType)
		}
	}

	occurred, err := growthNormalizeOccurredAt(input["occurred_at"])
	if err != nil {
		return SerializedEvent{}, err
	}
	out := SerializedEvent{fields: []eventField{
		{key: "event_id", value: eventIDValue},
		{key: "occurred_at", value: occurred},
		{key: "type", value: eventType},
	}}

	allFields := make([]string, 0, len(spec.required)+len(spec.optional))
	allFields = append(allFields, spec.required...)
	allFields = append(allFields, spec.optional...)
	for _, k := range allFields {
		if !present(k) {
			continue
		}
		v := input[k]
		if owner, ok := moduleFields[k]; ok && eventType == "module_used" {
			moduleValue, _ := input["module"].(string)
			if moduleValue != owner {
				return SerializedEvent{}, validationFail(k, "only allowed for module "+owner)
			}
		}
		switch k {
		case "anon_ref", "creator_ref", "channel_ref", "stream_ref":
			s, ok := growthValueString(v)
			if !ok || !growthHex(s, 64) {
				return SerializedEvent{}, validationFail(k, "must be 64 lowercase hex characters")
			}
		case "account_role":
			s, ok := growthValueString(v)
			if !ok || (s != "broadcaster" && s != "bot") {
				return SerializedEvent{}, validationFail(k, "unknown account role")
			}
		case "bot_state":
			s, ok := growthValueString(v)
			if !ok || !containsString(botStates, s) {
				return SerializedEvent{}, validationFail(k, "must be enabled, disabled or unknown")
			}
		case "platform":
			s, ok := growthValueString(v)
			if !ok || !containsString(platforms, s) {
				return SerializedEvent{}, validationFail(k, "must be twitch or kick")
			}
		case "scope":
			s, ok := growthValueString(v)
			if !ok || !containsString(scopes, s) {
				return SerializedEvent{}, validationFail(k, "must be authorized or ecosystem")
			}
		case "module":
			s, ok := growthValueString(v)
			if !ok || !containsString(modules, s) {
				return SerializedEvent{}, validationFail(k, "unknown module")
			}
		case "source":
			s, ok := growthValueString(v)
			if !ok || !containsString(sources, s) {
				return SerializedEvent{}, validationFail(k, "unknown source")
			}
		case "campaign":
			s, ok := growthValueString(v)
			if !ok || !IsValidCampaign(s) {
				return SerializedEvent{}, validationFail(k, "must be a lowercase slug of at most 64 characters")
			}
		case "metric":
			s, ok := growthValueString(v)
			moduleValue, _ := input["module"].(string)
			if !ok || !containsString(moduleMetrics[moduleValue], s) {
				return SerializedEvent{}, validationFail(k, "metric does not belong to module")
			}
		case "value":
			n, err := growthIntIn(k, v, 1, 1_000_000_000)
			if err != nil {
				return SerializedEvent{}, err
			}
			v = n
		case "plan_at_use":
			s, ok := growthValueString(v)
			if !present("creator_ref") || !ok || !containsString(creatorPlans, s) {
				return SerializedEvent{}, validationFail(k, "expected a known creator plan")
			}
		case "count":
			n, err := growthIntIn(k, v, 1, MaxCount)
			if err != nil {
				return SerializedEvent{}, err
			}
			v = n
		case "command_kind":
			s, ok := growthValueString(v)
			if !ok || !containsString(commandKinds, s) {
				return SerializedEvent{}, validationFail(k, "must be custom or built_in")
			}
		case "tts_characters":
			n, err := growthIntIn(k, v, 1, MaxTTSCharacters)
			if err != nil {
				return SerializedEvent{}, err
			}
			v = n
		case "product_action":
			s, ok := growthValueString(v)
			if !ok || !containsString(productActions, s) {
				return SerializedEvent{}, validationFail(k, "unknown product action")
			}
		case "input_origin":
			s, ok := growthValueString(v)
			platformValue, _ := input["platform"].(string)
			if !ok || !containsString(inputOrigins, s) || (containsString(platforms, s) && s != platformValue) {
				return SerializedEvent{}, validationFail(k, "invalid input origin")
			}
		case "measured_by":
			s, ok := growthValueString(v)
			if !ok || !containsString(measurementSrcs, s) || !present("tts_characters") {
				return SerializedEvent{}, validationFail(k, "requires a known source and character count")
			}
		case "credits_spent":
			n, err := growthIntIn(k, v, 1, 9_999_999)
			if err != nil {
				return SerializedEvent{}, err
			}
			v = n
		case "voice_tier":
			s, ok := growthValueString(v)
			if !ok || !containsString(voiceTiers, s) {
				return SerializedEvent{}, validationFail(k, "must be standard or ai")
			}
		case "overlay_seconds":
			n, err := growthIntIn(k, v, 1, MaxOverlaySeconds)
			if err != nil {
				return SerializedEvent{}, err
			}
			v = n
		case "stream_seconds":
			n, err := growthIntIn(k, v, 1, MaxStreamSeconds)
			if err != nil {
				return SerializedEvent{}, err
			}
			v = n
		case "action":
			s, ok := growthValueString(v)
			if !ok || !containsString(moderationActions, s) {
				return SerializedEvent{}, validationFail(k, "unknown action")
			}
		case "reason":
			s, ok := growthValueString(v)
			if !ok || !containsString(moderationReasons, s) {
				return SerializedEvent{}, validationFail(k, "unknown reason")
			}
		case "initiator":
			s, ok := growthValueString(v)
			if !ok || !containsString(moderationInitiators, s) {
				return SerializedEvent{}, validationFail(k, "must be automatic or manual")
			}
		case "outcome":
			s, ok := growthValueString(v)
			if !ok || !containsString(moderationOutcomes, s) {
				return SerializedEvent{}, validationFail(k, "only applied outcomes are reported")
			}
		}
		out.fields = append(out.fields, eventField{key: k, value: v})
	}
	if eventType == "module_used" {
		set := 0
		for _, k := range []string{"action", "reason", "initiator", "outcome"} {
			if present(k) {
				set++
			}
		}
		if set != 0 && set != 4 {
			return SerializedEvent{}, validationFail("action", "moderation needs action, reason, initiator and outcome together")
		}
		if set == 4 && present("count") {
			n, _ := growthSafeInteger(input["count"])
			if n != 1 {
				return SerializedEvent{}, validationFail("count", "must be 1 for a moderation action")
			}
		}
	}
	return out, nil
}
