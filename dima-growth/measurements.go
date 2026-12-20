package main

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Quantities never contribute to module usage counts. A successful moderation
// event represents one action, not one unique person or a verified bot.
type eventDetails struct {
	Metric                                 string
	Value                                  int
	InputOrigin, MeasuredBy, ProductAction string
	CreditsSpent                           int
	TTSCharacters                          int
	OverlaySeconds                         int
	StreamSeconds                          int
	VoiceTier                              string
	CommandKind                            string
	Action                                 string
	Reason                                 string
	Initiator                              string
}

var (
	moduleMetrics = map[string]map[string]bool{
		"commands": set("created", "enabled"),
		"timers":   set("active"),
		"overlays": set("connected", "component", "active_seconds"),
		"triggers": set("activated", "actions"),
		"tts":      set("credits", "characters"),
		"ai":       set("requests", "credits", "tokens"),
		"pets":     set("sessions", "interactions", "active_seconds"),
		"alerts":   set("delivered"),
	}
	commandKinds  = set("custom", "built_in")
	voiceTiers    = set("standard", "quality", "ai")
	actions       = set("ban", "timeout", "message_deleted", "attack_mitigated")
	reasons       = set("follow_bot", "spam", "ads", "self_promotion", "profanity", "insults", "scam", "raid", "rule", "other")
	initiators    = set("automatic", "manual")
	numericFields = set("value", "count", "stream_seconds", "overlay_seconds", "tts_characters", "credits_spent")
)

func parseDetails(e *Event, f map[string]string, i int) error {
	d := eventDetails{}
	for key, v := range f {
		valid := true
		switch key {
		case "metric":
			valid = moduleMetrics[e.Module][v]
			d.Metric = v
		case "value":
			// The decoder has already required a JSON number. Atoi
			// rejects fractions and exponent notation.
			n, err := strconv.Atoi(v)
			valid = err == nil && n >= 1 && n <= 1_000_000_000
			d.Value = n
		case "product_action":
			valid = dashboardActions[v] || v == purchase
			d.ProductAction = v
		case "input_origin":
			valid = e.Module == "tts" && (v == e.Platform || v == "creator_template" || v == "dashboard" || v == "unknown")
			d.InputOrigin = v
		case "measured_by":
			valid = e.Module == "tts" && f["tts_characters"] != "" && (v == "provider" || v == "cdom")
			d.MeasuredBy = v
		case "tts_characters", "overlay_seconds", "stream_seconds", "credits_spent":
			n, err := strconv.Atoi(v)
			if err != nil || !countShape.MatchString(v) {
				valid = false
				break
			}
			switch key {
			case "credits_spent":
				valid = e.Module == "tts"
				d.CreditsSpent = n
			case "tts_characters":
				valid = e.Module == "tts" && n <= 1000000
				d.TTSCharacters = n
			case "overlay_seconds":
				valid = e.Module == "overlays" && n <= 86400
				d.OverlaySeconds = n
			case "stream_seconds":
				valid = e.Type == "stream_ended" && n <= 604800
				d.StreamSeconds = n
			}
		case "voice_tier":
			valid = e.Module == "tts" && voiceTiers[v]
			d.VoiceTier = v
		case "command_kind":
			valid = e.Module == "commands" && commandKinds[v]
			d.CommandKind = v
		case "action", "reason", "initiator", "outcome":
			valid = e.Module == "moderation" && e.Count == 1 && actions[f["action"]] && reasons[f["reason"]] &&
				initiators[f["initiator"]] && f["outcome"] == "applied"
			d.Action, d.Reason, d.Initiator = f["action"], f["reason"], f["initiator"]
		}
		if !valid {
			return invalid("events[%d].%s: invalid measurement or field combination", i, key)
		}
	}
	e.eventDetails = d
	return nil
}

// Append only present extensions to preserve v1 fingerprints across upgrades.
func (d eventDetails) fingerprintDetails(write func(string)) {
	for _, pair := range [][2]string{
		{"tts_characters", strconv.Itoa(d.TTSCharacters)}, {"overlay_seconds", strconv.Itoa(d.OverlaySeconds)},
		{"stream_seconds", strconv.Itoa(d.StreamSeconds)}, {"voice_tier", d.VoiceTier}, {"command_kind", d.CommandKind},
		{"input_origin", d.InputOrigin}, {"measured_by", d.MeasuredBy}, {"credits_spent", strconv.Itoa(d.CreditsSpent)}, {"product_action", d.ProductAction},
		{"metric", d.Metric}, {"value", strconv.Itoa(d.Value)},
		{"action", d.Action}, {"reason", d.Reason}, {"initiator", d.Initiator},
	} {
		if pair[1] != "" && pair[1] != "0" {
			write(pair[0])
			write(pair[1])
		}
	}
	if d.Action != "" {
		write("outcome")
		write("applied")
	}
}

type moderationTotal struct {
	Action    string `json:"action"`
	Reason    string `json:"reason"`
	Initiator string `json:"initiator"`
	Count     int64  `json:"count"`
}
type measurements struct {
	TTSCredits     int64             `json:"tts_credits_spent"`
	TTSCharacters  int64             `json:"tts_characters"`
	OverlaySeconds int64             `json:"overlay_seconds"`
	StreamSeconds  int64             `json:"stream_seconds"`
	Commands       map[string]int64  `json:"commands_by_kind"`
	Voices         map[string]int64  `json:"tts_by_tier"`
	Moderation     []moderationTotal `json:"moderation"`
}

// The raw rows and recap share a five-year cutoff. Group only closed enums in
// one snapshot. Include unlinked ecosystem activity only in the global report.
func measure(ctx context.Context, tx pgx.Tx, from, to time.Time, creator string) (measurements, error) {
	result := measurements{Commands: map[string]int64{}, Voices: map[string]int64{}, Moderation: []moderationTotal{}}
	query := `SELECT coalesce(command_kind,''),coalesce(voice_tier,''),coalesce(moderation_action,''),
    coalesce(moderation_reason,''),coalesce(initiator,''),coalesce(sum(activity_count),0),
    coalesce(sum(tts_characters),0),coalesce(sum(overlay_seconds),0),coalesce(sum(stream_seconds),0),coalesce(sum(credits_spent),0)
    FROM growth_analytics_events WHERE occurred_at >= $1 AND occurred_at <= $2 AND
    (command_kind IS NOT NULL OR voice_tier IS NOT NULL OR moderation_action IS NOT NULL OR
     credits_spent IS NOT NULL OR tts_characters IS NOT NULL OR overlay_seconds IS NOT NULL OR stream_seconds IS NOT NULL)`
	args := []any{from, to}
	if creator != "" {
		query += " AND creator_ref=$3"
		args = append(args, creator)
	}
	rows, err := tx.Query(ctx, query+" GROUP BY 1,2,3,4,5 ORDER BY 1,2,3,4,5", args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, tier string
		var item moderationTotal
		var chars, overlay, stream, credits int64
		if err := rows.Scan(&kind, &tier, &item.Action, &item.Reason, &item.Initiator, &item.Count, &chars, &overlay, &stream, &credits); err != nil {
			return result, err
		}
		result.TTSCredits += credits
		result.TTSCharacters += chars
		result.OverlaySeconds += overlay
		result.StreamSeconds += stream
		if kind != "" {
			result.Commands[kind] += item.Count
		}
		if tier != "" {
			result.Voices[tier] += item.Count
		}
		if item.Action != "" {
			result.Moderation = append(result.Moderation, item)
		}
	}
	return result, rows.Err()
}
