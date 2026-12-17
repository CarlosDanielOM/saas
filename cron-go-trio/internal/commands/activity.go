package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const retention = 30 * 24 * time.Hour

func clip(s string, max int) string {
	return strings.Clone(doc.LimitRunes(s, max))
}

func activityData(input map[string]any) bson.M {
	out := bson.M{}
	kept := 0
	for key, v := range input {
		if kept == 12 {
			break
		}
		name := strings.Map(func(r rune) rune {
			if r == '.' || r == '$' || r == 0 {
				return '_'
			}
			return r
		}, clip(key, 40))
		if name == "" {
			continue
		}
		switch x := v.(type) {
		case nil, bool:
			out[name] = x
		case string:
			out[name] = safeText(x, 200)
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			n := doc.Float(x)
			if !doc.IsFinite(n) {
				continue
			}
			out[name] = doc.NumberValue(n)
		default:
			continue
		}
		kept++
	}
	return out
}

func activityID(channel, kind, key string) string {
	if key == "" {
		return doc.NewUUID()
	}
	wire := ast.StringifyJSON([]string{channel, kind, clip(key, 300)})
	digest := sha256.Sum256([]byte(wire))
	return hex.EncodeToString(digest[:20])
}

func activityRow(in ast.ActivityInput, now time.Time) bson.M {
	switch in.Kind {
	case "command", "bot_message", "twitch_event", "alert", "voice", "system", "account":
	default:
		return nil
	}
	name := ast.Trim(clip(in.Name, 100))
	if name == "" {
		return nil
	}
	outcome, reason := in.Outcome, ""
	switch outcome {
	case "failed", "blocked", "skipped":
		reason = clip(in.Reason, 64)
	default:
		outcome = "ok"
	}
	channel := clip(in.ChannelID, 32)
	at := now
	var duration any
	if in.DurationMs != nil {
		duration = doc.NumberValue(float64(max(0, *in.DurationMs)))
	}
	var id, login, actor string
	if in.Actor != nil {
		id = clip(in.Actor.ID, 32)
		login = ast.Lower(clip(in.Actor.Login, 64))
		actor = clip(in.Actor.Name, 64)
	}
	return bson.M{
		"_id": activityID(channel, in.Kind, in.DedupeKey), "at": at, "channelID": channel, "kind": in.Kind, "name": name,
		"outcome": outcome, "reason": reason, "actorID": id, "actorLogin": login, "actorName": actor,
		"text": safeText(in.Text, 300), "ref": clip(in.Ref, 300), "durationMs": duration, "data": activityData(in.Data),
		"service": "cron", "expiresAt": at.Add(retention),
	}
}
