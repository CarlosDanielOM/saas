package streams

import (
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// jsNumberBSON encodes a JavaScript Number value the way the MongoDB Node
// driver (bson 6.x serializeNumber) does: safe integers in the signed int32
// range, except negative zero, become BSON int32; every other value stays a
// BSON double. Only values whose TS source is a JavaScript Number pass through
// here; strings, dates, ObjectIDs and decoded heterogeneous BSON values are
// never converted.
func jsNumberBSON(value float64) any {
	if value == 0 && math.Signbit(value) {
		return value
	}
	if !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value &&
		value >= float64(math.MinInt32) && value <= float64(math.MaxInt32) {
		return int32(value)
	}
	return value
}

// applyMongooseTimestamps mirrors Mongoose's update timestamp middleware for a
// schema declared with timestamps: { createdAt: 'created_at', updatedAt:
// 'updated_at' } (StreamSessionSchema, StreamViewerSnapshotSchema and
// StreamSubscriptionLedgerSchema at bb6f4075). Every updateOne/findOneAndUpdate
// adds updated_at to $set with the operation time; updates with upsert: true
// also merge created_at into $setOnInsert. Mongoose only applies the latter on
// insert, so matched documents keep their original created_at.
func applyMongooseTimestamps(update bson.M, now time.Time, upsert bool) bson.M {
	set, _ := update["$set"].(bson.M)
	if set == nil {
		set = bson.M{}
	}
	set["updated_at"] = now
	update["$set"] = set
	if upsert {
		setOnInsert, _ := update["$setOnInsert"].(bson.M)
		if setOnInsert == nil {
			setOnInsert = bson.M{}
		}
		setOnInsert["created_at"] = now
		update["$setOnInsert"] = setOnInsert
	}
	return update
}

func closedOnlineReceiptUpdate(channel, eventKey string, recoverSnapshot bool, now time.Time) bson.M {
	update := bson.M{"$addToSet": bson.M{"applied_domain_event_keys": eventKey}}
	if recoverSnapshot {
		update["$set"] = bson.M{
			"channel":                    channel,
			"status":                     "live",
			"ended_at":                   nil,
			"last_seen_live_at":          now,
			"consecutive_offline_checks": 0,
		}
		update["$unset"] = bson.M{"closure_source": ""}
	}
	return applyMongooseTimestamps(update, now, false)
}

func touchLiveSessionUpdate(channel, eventKey string, now time.Time) bson.M {
	update := bson.M{"$set": bson.M{
		"channel":                    channel,
		"last_seen_live_at":          now,
		"consecutive_offline_checks": 0,
		"status":                     "live",
		"ended_at":                   nil,
	}}
	if eventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": eventKey}
	}
	return applyMongooseTimestamps(update, now, false)
}

func historicalSessionUpdate(input HistoricalSessionInput, now time.Time) bson.M {
	update := bson.M{"$setOnInsert": bson.M{
		"channelID":            input.ChannelID,
		"stream_id":            input.StreamID,
		"started_at":           input.StartedAt,
		"ended_at":             input.EndedAt,
		"status":               "orphaned",
		"closure_source":       "superseded",
		"channel":              input.Channel,
		"peak_viewers":         0,
		"average_viewers":      0,
		"sample_count":         0,
		"sample_total_viewers": 0,
		"duration_minutes":     jsNumberBSON(input.DurationMinutes),
		"follows":              0,
		"subs":                 0,
		"bits":                 0,
		"donations":            0,
		"messages":             0,
		"commands":             0,
	}}
	if input.EventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": input.EventKey}
	}
	return applyMongooseTimestamps(update, now, true)
}

func createLiveSessionUpdate(input CreateSessionInput) bson.M {
	update := bson.M{
		"$setOnInsert": bson.M{
			"channelID":            input.ChannelID,
			"stream_id":            input.StreamID,
			"started_at":           input.StartedAt,
			"peak_viewers":         0,
			"average_viewers":      0,
			"sample_count":         0,
			"sample_total_viewers": 0,
			"duration_minutes":     0,
			"follows":              0,
			"subs":                 0,
			"bits":                 0,
			"donations":            0,
			"messages":             0,
			"commands":             0,
		},
		"$set": bson.M{
			"channel":                    input.Channel,
			"status":                     "live",
			"ended_at":                   nil,
			"last_seen_live_at":          input.Now,
			"consecutive_offline_checks": 0,
		},
		"$unset": bson.M{"closure_source": ""},
	}
	if input.EventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": input.EventKey}
	}
	return applyMongooseTimestamps(update, input.Now, true)
}

func orphanLiveSessionUpdate(session *Session, startedAt, now time.Time) bson.M {
	return applyMongooseTimestamps(bson.M{"$set": bson.M{
		"ended_at":         startedAt,
		"status":           "orphaned",
		"closure_source":   "superseded",
		"duration_minutes": jsNumberBSON(getDurationMinutes(session.StartedAt, startedAt)),
	}}, now, false)
}

func markSessionOfflineUpdate(active *Session, endedAt time.Time, eventKey string, now time.Time) bson.M {
	update := bson.M{"$set": bson.M{
		"ended_at":                   endedAt,
		"status":                     "offline",
		"closure_source":             "eventsub",
		"duration_minutes":           jsNumberBSON(getDurationMinutes(active.StartedAt, endedAt)),
		"consecutive_offline_checks": 0,
	}}
	if eventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": eventKey}
	}
	return applyMongooseTimestamps(update, now, false)
}

func incrementSessionUpdate(field string, quantity float64, eventKey string, now time.Time) bson.M {
	update := bson.M{"$inc": bson.M{field: jsNumberBSON(quantity)}}
	if eventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": eventKey}
	}
	return applyMongooseTimestamps(update, now, false)
}

func timelineTrackingUpdate(at, now time.Time) bson.M {
	return applyMongooseTimestamps(bson.M{"$min": bson.M{"chat_tracking_started_at": at}}, now, false)
}

func viewerSnapshotDocument(snapshot ViewerSnapshot, now time.Time) bson.M {
	return bson.M{
		"channelID":   snapshot.ChannelID,
		"session_id":  snapshot.SessionID,
		"stream_id":   snapshot.StreamID,
		"captured_at": snapshot.CapturedAt,
		"viewers":     jsNumberBSON(snapshot.Viewers),
		"title":       snapshot.Title,
		"game_name":   snapshot.GameName,
		"messages":    jsNumberBSON(snapshot.Messages),
		"commands":    jsNumberBSON(snapshot.Commands),
		"created_at":  now,
		"updated_at":  now,
	}
}

func liveSessionSampleUpdate(input SampleUpdate, now time.Time) bson.M {
	return applyMongooseTimestamps(bson.M{"$set": bson.M{
		"stream_id":                  input.LiveStreamID,
		"sample_count":               jsNumberBSON(input.SampleCount),
		"sample_total_viewers":       jsNumberBSON(input.SampleTotal),
		"average_viewers":            jsNumberBSON(input.Average),
		"peak_viewers":               jsNumberBSON(input.Peak),
		"last_seen_live_at":          input.CapturedAt,
		"consecutive_offline_checks": 0,
	}}, now, false)
}

func offlineChecksUpdate(now time.Time) bson.M {
	return applyMongooseTimestamps(bson.M{"$inc": bson.M{"consecutive_offline_checks": 1}}, now, false)
}

func closeSnapshotSessionUpdate(updated *Session, now time.Time) bson.M {
	return applyMongooseTimestamps(bson.M{"$set": bson.M{
		"ended_at":         now,
		"status":           "orphaned",
		"closure_source":   "snapshot",
		"duration_minutes": jsNumberBSON(getDurationMinutes(updated.StartedAt, now)),
	}}, now, false)
}
