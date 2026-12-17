package memory

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

type actionPolicy struct {
	enabledKey      string
	threshold       float64
	reason, failure string
}

var policies = map[string]actionPolicy{
	"create":  {"autoApplyCreates", .72, "created_memory", "Failed to create or update memory"},
	"edit":    {"autoApplyEdits", .74, "updated_memory", "Failed to update memory"},
	"archive": {"autoApplyArchives", .8, "archived_memory", "Failed to update memory status"},
	"delete":  {"autoApplyPermanentDeletes", .88, "deleted_memory", "Failed to permanently delete memory"},
}

func skipReason(a, config bson.M, newChannel bool, deletes int) string {
	kind := doc.String(a, "action")
	if kind == "noop" {
		return "noop_action"
	}
	policy, ok := policies[kind]
	if !ok {
		return "unsupported_action"
	}
	if !enabled(config, policy.enabledKey) {
		return "auto_apply_" + kind + "_disabled"
	}
	if kind == "delete" && float64(deletes) >= number(config, "maxDeletesPerRun", 5) {
		return "max_deletes_per_run_reached"
	}
	threshold := number(config, kind+"MinConfidence", policy.threshold)
	if kind == "create" && newChannel {
		threshold = .5
	}
	if doc.Float(a, "confidence") < threshold {
		return kind + "_confidence_below_threshold"
	}
	if kind != "create" && doc.Trimmed(a, "targetMemoryId") == "" {
		return "missing_target_memory_id"
	}
	return ""
}

func ageDays(now, t time.Time) float64 {
	if t.IsZero() {
		return math.Inf(1)
	}
	return max(0, math.Floor(now.Sub(t).Hours()/24))
}

func deletionReason(now time.Time, m, cfg bson.M) string {
	if m == nil {
		return "memory_not_found"
	}
	if ageDays(now, doc.Time(m, "createdAt")) < number(cfg, "minMemoryAgeDaysForDelete", 30) {
		return "memory_too_new_for_delete"
	}
	last := doc.Time(m, "lastUsedAt")
	if last.IsZero() {
		last = doc.Time(m, "updatedAt")
	}
	if ageDays(now, last) < number(cfg, "minUnusedDaysForDelete", 21) {
		return "memory_recently_used_or_updated"
	}
	return ""
}

func violation(kind, risk string, subject, policy bson.M) string {
	user := doc.String(subject, "scope") == "user"
	if (user || kind == "known_user_fact") && doc.String(subject, "userID") == "" {
		return "User-scoped memories require a stable Twitch user ID"
	}
	if kind == "known_user_fact" && !user {
		return "Known user facts require a user subject"
	}
	if risk != "low" && !doc.Bool(policy, "allowSensitiveMemories") {
		return "Sensitive memories are disabled for this channel"
	}
	if kind == "running_joke" && !enabled(policy, "allowRunningJokes") {
		return "Running joke memories are disabled for this channel"
	}
	if user && !enabled(policy, "allowUserPreferenceMemories") {
		return "User memories are disabled for this channel"
	}
	return ""
}

func fingerprint(ch, kind string, subject bson.M, summary string) string {
	lower := cases.Lower(language.Und)
	input := strings.Join([]string{ch, kind, lower.String(first(doc.Trimmed(subject, "scope"), "channel")), lower.String(doc.Trimmed(subject, "username")), lower.String(doc.TrimSpace(summary))}, "|")
	return fmt.Sprintf("%x", sha256.Sum256([]byte(input)))
}

func shortened(text string, n int) string {
	if doc.RuneCount(text) <= n {
		return text
	}
	return doc.LimitRunes(text, n-3) + "..."
}

type applied struct {
	results []bson.M
	totals  bson.M
}

func (c *Client) apply(ctx context.Context, in Input, s *stream, actions []bson.M, learning bool) (applied, error) {
	out := applied{[]bson.M{}, bson.M{"proposed": 0, "applied": 0, "skipped": 0, "failed": 0}}
	var cfg bson.M
	if learning {
		p, err := c.personality(ctx, in.ChannelID)
		if err != nil {
			return out, err
		}
		cfg = doc.Map(p, "learningConfig")
		actions = actions[:min(len(actions), max(1, int(number(cfg, "maxActionsPerRun", 20))))]
	}
	deletes := 0
	for _, a := range actions {
		if err := in.check(ctx); err != nil {
			return out, err
		}
		kind := doc.String(a, "action")
		id := doc.String(a, "targetMemoryId")
		status, reason, failure := "skipped", "learning_disabled", ""
		if learning {
			reason = skipReason(a, cfg, len(s.existing) == 0, deletes)
			if reason == "" {
				result, err := c.change(ctx, in, s, a, cfg)
				if errors.Is(err, errInactive) || ctx.Err() != nil {
					return out, errInactive
				}
				switch {
				case err != nil:
					status, failure = "failed", policies[kind].failure
				case result.failure != "":
					status, failure = "failed", result.failure
				case result.skip != "":
					reason = result.skip
				default:
					status, reason, id = "applied", policies[kind].reason, result.id
					if kind == "delete" {
						deletes++
					}
				}
			}
		}
		out.results = append(out.results, bson.M{"action": kind, "targetMemoryId": id, "status": status, "reason": reason, "error": failure})
		out.totals[status] = out.totals[status].(int) + 1
	}
	out.totals["proposed"] = len(actions)
	return out, nil
}

type changeResult struct{ id, skip, failure string }

func (c *Client) change(ctx context.Context, in Input, s *stream, a, cfg bson.M) (changeResult, error) {
	kind := doc.String(a, "action")
	key := bson.M{"channelID": in.ChannelID}
	var m bson.M
	if kind != "create" {
		id, err := bson.ObjectIDFromHex(doc.String(a, "targetMemoryId"))
		if err != nil {
			return changeResult{}, err
		}
		key["_id"] = id
		m, err = c.repo.one(ctx, memories, key, nil)
		if err != nil {
			return changeResult{}, err
		}
		if kind == "delete" {
			if reason := deletionReason(c.env.Clock.Now(), m, cfg); reason != "" {
				return changeResult{skip: reason}, nil
			}
		}
		if m == nil {
			return changeResult{failure: "Memory not found"}, nil
		}
	}
	now := doc.JSTime(c.env.Clock.Now())
	actor := bson.M{"source": "system", "username": "stream_memory_worker", "userID": ""}
	patch := bson.M{"updatedAt": now}
	switch kind {
	case "delete":
		patch = nil
	case "archive":
		patch["status"] = "archived"
		patch["reviewReason"] = "auto_archive_" + in.Source
		patch["reviewedAt"] = now
		patch["reviewedBy"] = actor
	default:
		p, err := c.personality(ctx, in.ChannelID)
		if err != nil {
			return changeResult{}, err
		}
		subject := bson.M{"scope": "channel", "username": "", "userID": ""}
		if kind == "edit" {
			subject = doc.Map(m, "subject")
		}
		typ := first(doc.Trimmed(a, "type"), doc.String(m, "type"))
		risk := first(doc.Trimmed(a, "risk"), "low")
		if msg := violation(typ, risk, subject, doc.Map(p, "memoryPolicy")); msg != "" {
			return changeResult{failure: msg}, nil
		}
		content, summary := doc.Trimmed(a, "content"), doc.Trimmed(a, "summary")
		if kind == "create" {
			content = first(content, summary)
		}
		if content == "" && kind == "create" {
			return changeResult{failure: "channelID and content are required"}, nil
		}
		if content == "" || !slices.Contains([]string{"preference", "running_joke", "known_user_fact", "channel_lore", "boundary"}, typ) {
			return changeResult{}, errors.New("invalid memory")
		}
		summary = shortened(first(summary, content), 180)
		hash := fingerprint(in.ChannelID, typ, subject, summary)
		confidence := doc.Float(a, "confidence")
		if kind == "create" {
			m, err = c.repo.one(ctx, memories, bson.M{"channelID": in.ChannelID, "fingerprint": hash}, nil)
			if err != nil {
				return changeResult{}, err
			}
			patch["subject"] = subject
			patch["status"] = "confirmed"
			if m == nil {
				limit := number(doc.Map(p, "learningConfig"), "maxConfirmedMemories", 2000)
				if limit > 0 {
					count, err := c.repo.count(ctx, bson.M{"channelID": in.ChannelID, "status": "confirmed"})
					if err != nil {
						return changeResult{}, err
					}
					if float64(count) >= limit {
						return changeResult{failure: "Confirmed memory limit reached for this channel"}, nil
					}
				}
				key = nil
				m = bson.M{
					"_id":            bson.NewObjectIDFromTimestamp(now),
					"channelID":      in.ChannelID,
					"channel":        s.channelName,
					"createdAt":      now,
					"createdBy":      actor,
					"reviewReason":   "manual_status_set",
					"useCount":       0,
					"sourceEvidence": bson.A{},
					"__v":            0,
				}
			} else {
				key["_id"] = m["_id"]
				confidence = max(confidence, doc.Float(m, "confidence"))
				patch["reviewReason"] = "auto_confirm_threshold_met"
			}
		}
		patch["type"], patch["risk"], patch["confidence"] = typ, risk, doc.NumberValue(confidence)
		patch["content"], patch["summary"], patch["fingerprint"] = content, summary, hash
	}
	id, ok := m["_id"].(bson.ObjectID)
	if !ok {
		return changeResult{}, errors.New("invalid memory ID")
	}
	next := maps.Clone(m)
	if patch != nil {
		patch["qdrantPointID"] = pointID(m)
		maps.Copy(next, patch)
	}
	if err := c.syncPoint(ctx, in, next, kind == "delete"); err != nil {
		return changeResult{}, err
	}
	if err := in.check(ctx); err != nil {
		return changeResult{}, err
	}
	if key == nil {
		patch = next
	}
	if err := c.repo.write(ctx, key, patch); err != nil {
		if key == nil {
			// The insert can fail after a successful vector upsert. Clean up
			// only a point still owned by this exact memory and channel.
			if cleanupErr := c.syncPoint(ctx, in, next, true); cleanupErr != nil {
				c.env.Log.Warn("Stream memory vector cleanup failed", nil)
			}
		}
		return changeResult{}, err
	}
	return changeResult{id: id.Hex()}, nil
}
