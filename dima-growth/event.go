package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxBodyBytes    = 64 << 10
	maxEvents       = 100
	historyYears    = 5
	maxFutureSkew   = 5 * time.Minute
	maxCampaignLen  = 64  // runes
	maxCampaignSize = 192 // bytes
	maxRunOfMarks   = 3
	maxCount        = 1_000_000
)

// Event is one validated, normalized event. Absent optional fields are "".
type Event struct {
	eventDetails
	ID          string
	Type        string
	OccurredAt  time.Time // UTC, microsecond precision (PostgreSQL timestamptz)
	AnonRef     string
	CreatorRef  string
	ChannelRef  string
	StreamRef   string
	Platform    string
	AccountRole string
	BotState    string
	PlanAtUse   string
	Scope       string
	Module      string
	Source      string
	Campaign    string
	Count       int // module_used only; 1 when not sent, 0 for other types

	fingerprint [32]byte
}

// linksIdentity reports whether the event asserts anon_ref -> creator_ref.
func (e *Event) linksIdentity() bool {
	return (e.Type == "signup" || e.Type == "link") && e.AnonRef != "" && e.CreatorRef != ""
}

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return &validationError{msg: fmt.Sprintf(format, args...)}
}

var (
	enrollmentTypes = set("registration_started", "account_authorized", "dashboard_return", "feature_configured")
	platforms       = set("twitch", "kick")
	scopes          = set("authorized", "ecosystem")
	// Sources are a closed list so no raw URL or referrer text can be stored.
	sources = set("direct", "referral", "search", "social", "email", "paid", "twitch", "kick", "docs", "partner", "other")
	modules = set("commands", "timers", "overlays", "triggers", "tts", "moderation", "alerts", "ai",
		"rewards", "sounds", "widgets", "analytics", "goals", "roulettes", "pets", "clips", "games")

	knownFields = set("event_id", "occurred_at", "type", "anon_ref", "creator_ref", "channel_ref", "account_role", "bot_state",
		"stream_ref", "platform", "scope", "module", "source", "campaign", "count", "stream_seconds", "tts_characters", "voice_tier", "overlay_seconds", "command_kind", "action", "reason", "initiator", "outcome", "input_origin", "measured_by", "credits_spent", "plan_at_use", "product_action", "metric", "value")

	// Fields after the common three, per type.
	typeSpecs = map[string]struct{ required, optional []string }{
		"registration_started": {required: []string{"anon_ref"}},
		"account_authorized":   {required: []string{"creator_ref", "platform", "channel_ref", "account_role"}},
		"dashboard_return":     {required: []string{"creator_ref"}},
		"feature_configured":   {required: []string{"creator_ref", "platform", "channel_ref", "module"}},
		"product_action":       {required: []string{"creator_ref", "product_action"}},
		"visit":                {required: []string{"anon_ref", "source"}, optional: []string{"campaign"}},
		"signup":               {required: []string{"creator_ref"}, optional: []string{"anon_ref"}},
		"link":                 {required: []string{"anon_ref", "creator_ref"}},
		"module_metric":        {required: []string{"platform", "channel_ref", "scope", "module", "metric", "value"}, optional: []string{"creator_ref", "stream_ref"}},
		"module_used":          {required: []string{"platform", "channel_ref", "scope", "module"}, optional: []string{"creator_ref", "stream_ref", "plan_at_use", "count", "tts_characters", "voice_tier", "overlay_seconds", "command_kind", "action", "reason", "initiator", "outcome", "input_origin", "measured_by", "credits_spent"}},
		"stream_observed":      {required: []string{"platform", "creator_ref", "channel_ref", "stream_ref", "bot_state"}, optional: []string{"plan_at_use"}},
		"stream_ended":         {required: []string{"platform", "channel_ref", "stream_ref", "scope", "stream_seconds"}, optional: []string{"creator_ref"}},
	}

	// Fixed order for fingerprints.
	fingerprintFields = []string{"anon_ref", "creator_ref", "channel_ref", "stream_ref", "platform", "scope", "module", "source", "campaign", "count"}

	rfc3339Shape = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`)
	countShape   = regexp.MustCompile(`^[1-9][0-9]{0,6}$`)
)

func set(values ...string) map[string]bool {
	m := make(map[string]bool, len(values))
	for _, v := range values {
		m[v] = true
	}
	return m
}

// parseEvents strictly decodes {"events":[...]}: exact lowercase keys, no
// duplicates, no nulls, strings and declared integer fields only, no
// trailing data, 1..maxEvents events. It never echoes submitted values.
func parseEvents(body []byte, now time.Time) ([]Event, error) {
	return parseBatch(body, now, knownFields, numericFields, buildEvent)
}

func parseBatch[T any](body []byte, now time.Time, known, numeric map[string]bool,
	build func(map[string]string, int, time.Time) (T, error)) ([]T, error) {
	if len(body) == 0 {
		return nil, invalid("empty body")
	}
	if !utf8.Valid(body) {
		return nil, invalid("body is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()

	if err := expectDelim(dec, '{', "body must be a JSON object"); err != nil {
		return nil, err
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, malformed(err)
	}
	if key, ok := tok.(string); !ok || key != "events" {
		return nil, invalid(`body must be {"events":[...]}`)
	}
	if err := expectDelim(dec, '[', `"events" must be an array`); err != nil {
		return nil, err
	}
	var events []T
	for dec.More() {
		if len(events) == maxEvents {
			return nil, invalid("at most %d events per request", maxEvents)
		}
		idx := len(events)
		fields, err := readEventObject(dec, idx, known, numeric)
		if err != nil {
			return nil, err
		}
		ev, err := build(fields, idx, now)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	if err := expectDelim(dec, ']', `"events" must be an array`); err != nil {
		return nil, err
	}
	if err := expectDelim(dec, '}', `body must contain only "events"`); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalid("unexpected data after the JSON object")
	}
	if len(events) == 0 {
		return nil, invalid(`"events" must contain at least one event`)
	}
	return events, nil
}

func malformed(err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return invalid("malformed JSON at byte %d", se.Offset)
	}
	return invalid("malformed JSON")
}

func expectDelim(dec *json.Decoder, want json.Delim, msg string) error {
	tok, err := dec.Token()
	if err != nil {
		return malformed(err)
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return invalid("%s", msg)
	}
	return nil
}

func readEventObject(dec *json.Decoder, idx int, known, numeric map[string]bool) (map[string]string, error) {
	if err := expectDelim(dec, '{', fmt.Sprintf("events[%d]: must be an object", idx)); err != nil {
		return nil, err
	}
	fields := make(map[string]string, 8)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, malformed(err)
		}
		key, _ := tok.(string)
		if !known[key] {
			return nil, invalid("events[%d]: unknown field", idx)
		}
		if _, dup := fields[key]; dup {
			return nil, invalid("events[%d].%s: duplicate field", idx, key)
		}
		tok, err = dec.Token()
		if err != nil {
			return nil, malformed(err)
		}
		switch v := tok.(type) {
		case string:
			if numeric[key] {
				return nil, invalid("events[%d].%s: must be a JSON integer", idx, key)
			}
			fields[key] = v
		case json.Number:
			if !numeric[key] {
				return nil, invalid("events[%d].%s: must be a string", idx, key)
			}
			fields[key] = v.String()
		default:
			if numeric[key] {
				return nil, invalid("events[%d].%s: must be a JSON integer", idx, key)
			}
			return nil, invalid("events[%d].%s: must be a string", idx, key)
		}
	}
	if err := expectDelim(dec, '}', fmt.Sprintf("events[%d]: must be an object", idx)); err != nil {
		return nil, err
	}
	return fields, nil
}

func buildEvent(f map[string]string, idx int, now time.Time) (Event, error) {
	ev := Event{ID: f["event_id"], Type: f["type"]}
	if !isLowerHex(ev.ID, 32) {
		return ev, invalid("events[%d].event_id: must be 32 lowercase hex characters", idx)
	}
	spec, ok := typeSpecs[ev.Type]
	if !ok {
		return ev, invalid("events[%d].type: must be one of visit, signup, link, module_used, module_metric, stream_observed, stream_ended, product_action, registration_started, account_authorized, dashboard_return, feature_configured", idx)
	}
	t, err := parseOccurredAt(f["occurred_at"], now)
	if err != nil {
		return ev, invalid("events[%d].occurred_at: %s", idx, err.Error())
	}
	ev.OccurredAt = t

	allowed := map[string]bool{"event_id": true, "type": true, "occurred_at": true}
	for _, name := range spec.required {
		allowed[name] = true
		if _, ok := f[name]; !ok {
			return ev, invalid("events[%d].%s: required for type %s", idx, name, ev.Type)
		}
	}
	for _, name := range spec.optional {
		allowed[name] = true
	}
	for name := range f {
		if !allowed[name] {
			return ev, invalid("events[%d].%s: not allowed for type %s", idx, name, ev.Type)
		}
	}

	for name, value := range f {
		var bad string
		switch name {
		case "event_id", "type", "occurred_at":
			continue
		case "anon_ref", "creator_ref", "channel_ref", "stream_ref":
			if !isLowerHex(value, 64) {
				bad = "must be 64 lowercase hex characters"
			}
		case "platform":
			if !platforms[value] {
				bad = "must be twitch or kick"
			}
		case "plan_at_use":
			if f["creator_ref"] == "" || (value != "free" && value != "premium" && value != "pro") {
				bad = "expected a known creator plan"
			}
			ev.PlanAtUse = value
		case "bot_state":
			if value != "enabled" && value != "disabled" && value != "unknown" {
				bad = "expected enabled, disabled or unknown"
			}
			ev.BotState = value
		case "account_role":
			if value != "broadcaster" && value != "bot" {
				bad = "must be broadcaster or bot"
			}
		case "scope":
			if !scopes[value] {
				bad = "must be authorized or ecosystem"
			}
		case "module":
			if !modules[value] {
				bad = "unknown module"
			}
		case "source":
			if !sources[value] {
				bad = "unknown source"
			}
		case "campaign":
			if !validCampaign(value) {
				bad = "must be a lowercase slug (letters, digits, marks, '-' or '_'; at most 64 characters)"
			}
		case "count":
			n, err := strconv.Atoi(value)
			if !countShape.MatchString(value) || err != nil || n < 1 || n > maxCount {
				bad = "must be an integer from 1 to 1000000"
			}
			ev.Count = n
		}
		if bad != "" {
			return ev, invalid("events[%d].%s: %s", idx, name, bad)
		}
	}
	ev.AnonRef = f["anon_ref"]
	ev.CreatorRef = f["creator_ref"]
	ev.ChannelRef = f["channel_ref"]
	ev.StreamRef = f["stream_ref"]
	ev.Platform = f["platform"]
	ev.AccountRole = f["account_role"]
	ev.Scope = f["scope"]
	ev.Module = f["module"]
	ev.Source = f["source"]
	ev.Campaign = f["campaign"]
	if ev.Type == "module_used" && ev.Count == 0 {
		ev.Count = 1
	}
	if err := parseDetails(&ev, f, idx); err != nil {
		return ev, err
	}
	ev.fingerprint = fingerprint(&ev)
	return ev, nil
}

// Keep whole UTC dates, dropping the oldest date at its fifth anniversary.
// The private engine's retention is independent of product display limits.
func historyStart(now time.Time) time.Time {
	return now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1).AddDate(-historyYears, 0, 0)
}

func parseOccurredAt(s string, now time.Time) (time.Time, error) {
	if !rfc3339Shape.MatchString(s) {
		return time.Time{}, errors.New("must be an RFC 3339 timestamp")
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, errors.New("must be an RFC 3339 timestamp")
	}
	t = t.UTC().Truncate(time.Microsecond)
	if t.Before(historyStart(now)) {
		return time.Time{}, errors.New("older than the five-year retention window")
	}
	if t.After(now.Add(maxFutureSkew)) {
		return time.Time{}, errors.New("more than 5 minutes in the future")
	}
	return t, nil
}

func isLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validCampaign accepts a bounded Unicode slug: lowercase or uncased letters,
// decimal digits, combining marks (after a base character, at most 3 in a
// row) and single '-' or '_' separators between them. Everything else is
// refused, including U+FFFD (invalid UTF-8 or lone surrogate escapes),
// controls, format characters (ZWJ, bidi), spaces, punctuation (so no URLs),
// symbols and variation selectors.
func validCampaign(s string) bool {
	if s == "" || len(s) > maxCampaignSize || !utf8.ValidString(s) {
		return false
	}
	runes, marks := 0, 0
	prevSep, prevBase := false, false
	for _, r := range s {
		runes++
		if runes > maxCampaignLen {
			return false
		}
		switch {
		case r == '-' || r == '_':
			if runes == 1 || prevSep {
				return false
			}
			prevSep, prevBase, marks = true, false, 0
		case unicode.IsLetter(r) && !unicode.IsUpper(r) && !unicode.IsTitle(r), unicode.IsDigit(r):
			prevSep, prevBase, marks = false, true, 0
		case (unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r)) && !isIgnorableMark(r):
			marks++
			if !prevBase || marks > maxRunOfMarks {
				return false
			}
		default:
			return false
		}
	}
	return !prevSep
}

func isIgnorableMark(r rune) bool {
	return r == 0x034F || // combining grapheme joiner
		(r >= 0xFE00 && r <= 0xFE0F) || // variation selectors
		(r >= 0xE0100 && r <= 0xE01EF) ||
		(r >= 0x180B && r <= 0x180F) // Mongolian free variation selectors
}

func fingerprint(e *Event) [32]byte {
	h := sha256.New()
	write := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	write(e.Type)
	write(e.OccurredAt.UTC().Format(time.RFC3339Nano))
	values := map[string]string{
		"anon_ref": e.AnonRef, "creator_ref": e.CreatorRef, "channel_ref": e.ChannelRef,
		"stream_ref": e.StreamRef, "platform": e.Platform, "scope": e.Scope, "module": e.Module,
		"source": e.Source, "campaign": e.Campaign,
	}
	if e.Count > 0 {
		values["count"] = strconv.Itoa(e.Count)
	}
	for _, name := range fingerprintFields {
		write(name)
		write(values[name])
	}
	e.fingerprintDetails(write)
	if e.PlanAtUse != "" {
		write("plan_at_use")
		write(e.PlanAtUse)
	}
	if e.BotState != "" {
		write("bot_state")
		write(e.BotState)
	}
	if e.AccountRole != "" {
		write("account_role")
		write(e.AccountRole)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}
