package registry

import (
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/gifts"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func count(collection, metric string, filter any, fields ...string) core.QueueCount {
	c := core.QueueCount{Collection: collection, Metric: metric, Filter: filter}
	for _, f := range fields {
		direction := 1
		if strings.HasPrefix(f, "-") {
			f = f[1:]
			direction = -1
		}
		c.Hint = append(c.Hint, bson.E{Key: f, Value: direction})
	}
	return c
}

// Match the workers' indexed ready sets. Batch projections report rows
// awaiting a processed marker, including rows in a replayable checkpoint.
func documentQueues(name string) func(time.Time) []core.QueueCount {
	switch name {
	case "dashboard-activity", "stream-activity", "roulette-actions", "roulette-completion", "widgets", "duel", "credit-gifts", "semantic-moderation", "domain-events", "follow-defense-actions", "media-optimize":
	default:
		return nil
	}
	return func(now time.Time) []core.QueueCount {
		due := func(collection, field string) core.QueueCount {
			f := bson.M{field: bson.M{"$ne": nil, "$lte": now.UnixMilli()}}
			if name == "duel" {
				f["leaseUntil"] = bson.M{"$lte": now.UnixMilli()}
			}
			return count(collection, "pending", f, field)
		}
		switch name {
		case "dashboard-activity":
			return []core.QueueCount{count("stream_activities", "pending", bson.M{"dashboardProcessed": nil, "kind": bson.M{"$in": bson.A{"command", "message"}}, "occurredAt": bson.M{"$lte": now}, "expiresAt": bson.M{"$gt": now}}, "dashboardProcessed", "kind", "occurredAt", "_id")}
		case "stream-activity":
			return []core.QueueCount{count("stream_activities", "pending", bson.M{"processed": false, "expiresAt": bson.M{"$gt": now}}, "processed", "occurredAt", "_id")}
		case "roulette-actions":
			return []core.QueueCount{due("roulette_channels", "actionDueAt")}
		case "roulette-completion":
			return []core.QueueCount{due("roulette_channels", "dueAt")}
		case "widgets":
			return []core.QueueCount{due("widget_channels", "dueAt")}
		case "duel":
			return []core.QueueCount{due("duel_widgets", "dueAt"), due("duel_moderator_restores", "dueAt")}
		case "credit-gifts":
			return []core.QueueCount{count(gifts.Collection, "pending", gifts.ClaimFilter(now), "nextAttemptAt", "leaseUntil")}
		case "semantic-moderation":
			f := bson.M{"state": "pending", "deadline": bson.M{"$gt": now}}
			return []core.QueueCount{count("moderation_decisions", "pending", f, "state", "deadline", "createdAt"), count("moderation_variation_jobs", "pending", f, "state", "createdAt")}
		case "domain-events":
			const coll = "domain_event_deliveries"
			return []core.QueueCount{
				count(coll, "pending", bson.M{"status": bson.M{"$in": bson.A{"pending", "retry"}}}, "status"),
				count(coll, "processing", bson.M{"status": "processing"}, "status"),
				count(coll, "dead", bson.M{"status": "dead"}, "status"),
				// Separate retained editor authorization failures from the last
				// 24 hours of incidents. Never change delivery state or replay.
				count(coll, "dead_auth", bson.M{
					"consumer": "stream-operations-v1", "status": "dead", "lastErrorCode": "handler_failed",
					"deadLetteredAt":      bson.M{"$lt": now.Add(-24 * time.Hour)},
					"lastDeadLetterError": bson.Regex{Pattern: `^Reconciling channel editors failed: (?:Invalid OAuth token|\[⚠️\] Streamer does not have valid permissions to access this feature[^;\r\n]*|Twitch editor lookup failed \(40[13]\): authorization required|Unable to refresh Twitch streamer token)(?:\r?\n|$)`},
				}, "consumer", "status", "updatedAt", "_id"),
			}
		case "follow-defense-actions":
			return []core.QueueCount{count("follow_defense_actions", "pending", bson.M{"status": "pending", "expiresAt": bson.M{"$gt": now}}, "status", "expiresAt")}
		case "media-optimize":
			return []core.QueueCount{count("mediaassets", "pending", bson.M{"optimize.status": "pending", "deletedAt": nil, "scope": bson.M{"$ne": "system"}, "s3Key": bson.M{"$not": bson.Regex{Pattern: "^library/thumbnails/"}}}, "optimize.status", "optimize.nextAttemptAt", "-createdAt")}
		}
		return nil
	}
}
