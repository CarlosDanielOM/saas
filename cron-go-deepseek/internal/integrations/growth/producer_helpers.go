package growth

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxMetricValue   = int64(1_000_000_000)
	maxCreditsSpent  = int64(9_999_999)
	maxReceiptLength = 400
)

var shippedCommandFuncs = map[string]bool{
	"amor": true, "anuncio": true, "cancelpoll": true, "cancelpredi": true, "clearChat": true,
	"commands": true, "createClip": true, "createCommand": true, "createCommandTimer": true,
	"deleteCommand": true, "deleteCommandTimer": true, "disableCommand": true, "duel": true,
	"editCommand": true, "editCommandTimer": true, "enableCommand": true, "endpoll": true,
	"endpredi": true, "followage": true, "game": true, "lockpredi": true, "mecabe": true,
	"memide": true, "mod": true, "onlyemotes": true, "poll": true, "ponerla": true,
	"predi": true, "promo": true, "ruletarusa": true, "shoutout": true, "speach": true,
	"sumimetro": true, "title": true, "unmod": true, "unvip": true, "vanish": true, "vip": true,
}

func growthPartString(part any) string {
	switch v := part.(type) {
	case nil:
		return ""
	case string:
		return v
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if math.Trunc(v) == v && math.Abs(v) < 1e21 {
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case fmt.Stringer:
		return v.String()
	default:
		return ""
	}
}

// GrowthReceipt joins ID parts into a clean receipt, or returns false when a
// part is empty or the joined value is not a clean identifier.
func GrowthReceipt(parts ...any) (string, bool) {
	stringsParts := make([]string, len(parts))
	for i, part := range parts {
		s := growthPartString(part)
		if s == "" {
			return "", false
		}
		stringsParts[i] = s
	}
	value := strings.Join(stringsParts, "/")
	if utf8.RuneCountInString(value) > maxReceiptLength || !utf8.ValidString(value) ||
		!growthTrimmed(value) || strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || (r >= 0x7f && r <= 0x9f) }) >= 0 {
		return "", false
	}
	return value, true
}

// CommandKind classifies a command as built_in or custom.
func CommandKind(command map[string]any) string {
	if command == nil {
		return "custom"
	}
	if reserved, _ := command["reserved"].(bool); reserved {
		return "built_in"
	}
	if fn, ok := command["func"].(string); ok && shippedCommandFuncs[fn] {
		return "built_in"
	}
	return "custom"
}

func growthMetric(ctx context.Context, c *Client, channel, module, name string, id any) {
	receiptPart := growthPartString(id)
	if name == "created" {
		receipt, ok := GrowthReceipt(receiptPart)
		if !ok {
			return
		}
		c.RecordChannel(ctx, channel, Milestone{Type: "module_metric", Module: module, Metric: name, Value: 1, Receipt: receipt}, "twitch")
		return
	}
	receipt, ok := GrowthReceipt(receiptPart, growthNewUUID())
	if !ok {
		return
	}
	c.RecordChannel(ctx, channel, Milestone{Type: "module_metric", Module: module, Metric: name, Value: 1, Receipt: receipt}, "twitch")
}

// RecordCommandCreated records a first-time command/keyword save.
func (c *Client) RecordCommandCreated(ctx context.Context, channelID string, commandID any) {
	growthMetric(ctx, c, channelID, "commands", "created", commandID)
}

// RecordCommandEnabled records an off-to-on command transition.
func (c *Client) RecordCommandEnabled(ctx context.Context, channelID string, commandID any) {
	growthMetric(ctx, c, channelID, "commands", "enabled", commandID)
}

// RecordTimerActive records an off-to-on timer activation.
func (c *Client) RecordTimerActive(ctx context.Context, channelID string, timerID any) {
	growthMetric(ctx, c, channelID, "timers", "active", timerID)
}

// RecordTimerDelivered records a timer message posted to chat.
func (c *Client) RecordTimerDelivered(ctx context.Context, channelID string, timerID any, firedAtMs int64) {
	if math.IsNaN(float64(firedAtMs)) || math.IsInf(float64(firedAtMs), 0) {
		return
	}
	receipt, ok := GrowthReceipt(growthPartString(timerID), firedAtMs)
	if !ok {
		return
	}
	c.RecordChannel(ctx, channelID, Milestone{
		Type: "module_used", Module: "timers", Receipt: receipt,
		OccurredAt: time.UnixMilli(firedAtMs).UTC(),
	}, "twitch")
}

var spamCategoryReasons = []string{"spam", "ads", "self_promotion", "profanity", "insults"}

// SpamProtectionReason picks the highest-scoring spam category, else spam.
func SpamProtectionReason(scores any) string {
	m, ok := growthAsMap(scores)
	if !ok {
		return "spam"
	}
	bestReason := "spam"
	var bestScore float64
	found := false
	for _, reason := range spamCategoryReasons {
		raw, ok := m[reason].(float64)
		if !ok {
			if n, okInt := growthSafeInteger(m[reason]); okInt {
				raw = float64(n)
				ok = true
			}
		}
		if !ok || math.IsNaN(raw) || math.IsInf(raw, 0) {
			continue
		}
		if !found || raw > bestScore {
			bestReason, bestScore, found = reason, raw, true
		}
	}
	return bestReason
}

// ModerationRuleReason maps emote spam to spam, other channel rules to rule.
func ModerationRuleReason(ruleType any) string {
	if ruleType == "emote_spam" {
		return "spam"
	}
	return "rule"
}

// ModerationApplied reports the applied Twitch action, or "" when none.
func ModerationApplied(action any, timeoutSeconds any) string {
	s, _ := action.(string)
	switch s {
	case "delete":
		return "message_deleted"
	case "ban":
		return "ban"
	case "timeout":
		if seconds, ok := timeoutSeconds.(float64); ok && seconds > 0 {
			return "timeout"
		}
		if seconds, ok := growthSafeInteger(timeoutSeconds); ok && seconds > 0 {
			return "timeout"
		}
		return "ban"
	default:
		return ""
	}
}

// ModerationAppliedInput is the applied moderation event details.
type ModerationAppliedInput struct {
	Action     string
	Reason     string
	Initiator  string
	Receipt    string
	OccurredAt time.Time
}

// RecordModerationApplied records an applied moderation action.
func (c *Client) RecordModerationApplied(ctx context.Context, channelID string, input ModerationAppliedInput) {
	if input.Receipt == "" {
		return
	}
	c.RecordChannel(ctx, channelID, Milestone{
		Type: "module_used", Module: "moderation", Receipt: input.Receipt,
		Action: input.Action, Reason: input.Reason, Initiator: input.Initiator, Outcome: "applied",
		OccurredAt: input.OccurredAt,
	}, "twitch")
}

// LLMCreditsForCost mirrors the llm branch of ingestPolarSHEvent.
func LLMCreditsForCost(costUSD float64) int64 {
	if math.IsNaN(costUSD) || math.IsInf(costUSD, 0) || costUSD <= 0 {
		return 0
	}
	cents := math.Round(costUSD*100*1e8) / 1e8
	text := strconv.FormatFloat(cents, 'f', -1, 64)
	if len(text) > 12 {
		if parsed, err := strconv.ParseFloat(text[:12], 64); err == nil {
			cents = parsed
		}
	}
	return int64(math.Ceil(cents * 1000))
}

func positiveLimit(value int64, max int64) (int64, bool) {
	if value >= 1 && value <= max {
		return value, true
	}
	return 0, false
}

// StreamEndedMilestone builds a stream_ended milestone for a recent closure.
func StreamEndedMilestone(session map[string]any, endedAt time.Time, nowMs int64) *Milestone {
	streamID, ok := providerStreamID(session["stream_id"])
	if !ok {
		return nil
	}
	started, okStarted := growthTimeValue(session["started_at"])
	ended := endedAt
	if ended.IsZero() || !okStarted {
		return nil
	}
	if nowMs-ended.UnixMilli() > streamEndedMaxAgeMs {
		return nil
	}
	seconds := int64(math.Round(float64(ended.Sub(started).Milliseconds()) / 1000))
	seconds, ok = positiveLimit(seconds, MaxStreamSeconds)
	if !ok {
		return nil
	}
	return &Milestone{
		Type: "stream_ended", StreamID: streamID, StreamSeconds: seconds,
		OccurredAt: time.UnixMilli(ended.UnixMilli()).UTC(),
	}
}

// RecordStreamEnded records a closed live session.
func (c *Client) RecordStreamEnded(ctx context.Context, channelID string, session map[string]any, endedAt time.Time, platform string) {
	if platform == "" {
		platform = "twitch"
	}
	nowMs := time.Now().UnixMilli()
	if c != nil {
		nowMs = c.growthNowMs()
	}
	milestone := StreamEndedMilestone(session, endedAt, nowMs)
	if milestone != nil {
		c.RecordChannel(ctx, channelID, *milestone, platform)
	}
}

func providerStreamID(value any) (string, bool) {
	s, ok := value.(string)
	if !ok || strings.HasPrefix(s, "stream-") {
		return "", false
	}
	return GrowthReceipt(s)
}

// RecordStreamObserved records a fresh verified live sighting.
func (c *Client) RecordStreamObserved(ctx context.Context, channelID string, streamID any, observedAt time.Time, receipt string, platform string) {
	if platform == "" {
		platform = "twitch"
	}
	id, ok := providerStreamID(streamID)
	if !ok || receipt == "" || observedAt.IsZero() {
		return
	}
	nowMs := time.Now().UnixMilli()
	if c != nil {
		nowMs = c.growthNowMs()
	}
	at := observedAt.UnixMilli()
	if nowMs-at > StreamObservedMaxAgeMs || at-nowMs > StreamObservedMaxSkewMs {
		return
	}
	c.RecordChannel(ctx, channelID, Milestone{
		Type: "stream_observed", StreamID: id, OccurredAt: time.UnixMilli(at).UTC(), Receipt: receipt,
	}, platform)
}

// OnlineEnvelope is the structural subset of a journaled stream.online event.
type OnlineEnvelope struct {
	EventKey                 string
	Source                   string
	Type                     string
	StreamID                 string
	JournaledAt              time.Time
	PayloadID                string
	MetadataMessageTimestamp string
	StaleRetry               bool
}

// OnlineObservation is the verified sighting derived from a stream.online envelope.
type OnlineObservation struct {
	StreamID   string
	ObservedAt time.Time
	Receipt    string
}

// OnlineObservationFromEvent validates a stream.online envelope.
func OnlineObservationFromEvent(event OnlineEnvelope, nowMs int64) (*OnlineObservation, bool) {
	if event.Source != "twitch-eventsub" || event.Type != "stream.started" || event.StaleRetry {
		return nil, false
	}
	rawStream := event.StreamID
	if rawStream == "" {
		rawStream = event.PayloadID
	}
	streamID, ok := providerStreamID(rawStream)
	if !ok {
		return nil, false
	}
	receipt, ok := GrowthReceipt("online", event.EventKey)
	if !ok {
		return nil, false
	}
	journaled := event.JournaledAt.UnixMilli()
	if event.JournaledAt.IsZero() {
		return nil, false
	}
	var at int64
	hasStamp := false
	if event.MetadataMessageTimestamp != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, event.MetadataMessageTimestamp); err == nil {
			at = parsed.UnixMilli()
			hasStamp = true
		}
	}
	if !hasStamp {
		at = journaled
	}
	if nowMs-journaled > StreamObservedMaxAgeMs || nowMs-at > StreamObservedMaxAgeMs || at-nowMs > StreamObservedMaxSkewMs {
		return nil, false
	}
	return &OnlineObservation{StreamID: streamID, ObservedAt: time.UnixMilli(at).UTC(), Receipt: receipt}, true
}

// RecordOnlineObserved records a verified stream.started delivery.
func (c *Client) RecordOnlineObserved(ctx context.Context, channelID string, event OnlineEnvelope) {
	if c == nil {
		return
	}
	observation, ok := OnlineObservationFromEvent(event, c.growthNowMs())
	if !ok {
		return
	}
	c.RecordStreamObserved(ctx, channelID, observation.StreamID, observation.ObservedAt, observation.Receipt, "twitch")
}

// RecordStreamConfirmed records a Helix live confirmation.
func (c *Client) RecordStreamConfirmed(ctx context.Context, channelID string, streamID any, capturedAt time.Time) {
	if capturedAt.IsZero() {
		return
	}
	receipt, ok := GrowthReceipt("helix", capturedAt.UnixMilli())
	if !ok {
		return
	}
	c.RecordStreamObserved(ctx, channelID, streamID, capturedAt, receipt, "twitch")
}
