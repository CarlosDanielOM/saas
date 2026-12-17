package indexes

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// dimabot/src/schemas/{stream_session,stream_viewer_snapshot,stream_timeline,
// stream_subscription_ledger,stream_activity,dashboard_activity,dashboard_insights}.schema.ts
var (
	sessions = collection("streamsessions",
		index("channelID"), index("stream_id"), index("started_at"), index("ended_at"), index("status"),
		index("channelID", "-started_at"), index("channelID", "-started_at", "ended_at"),
		unique("channelID", "stream_id"),
		with(options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"ended_at": nil}), "channelID", "ended_at"))
	snapshots = collection("streamviewersnapshots",
		index("channelID"), index("session_id"), index("stream_id"), index("captured_at"),
		index("channelID", "-captured_at"), index("session_id", "captured_at"))
	markers = collection("stream_markers",
		unique("channelID", "session_id", "key"),
		index("channelID", "session_id", "occurredAt", "_id"),
		index("channelID", "session_id", "kind", "occurredAt", "_id"),
		ttl("expiresAt"))
	subscriptions = collection("stream_subscription_ledgers",
		index("platform"), index("streamer_id"), index("user_id"), index("sub_tier_normalized"), index("status"), index("last_event_at"),
		index("streamer_id", "status"),
		index("platform", "streamer_id", "user_id", "-last_event_at"),
		with(options.Index().SetUnique(true).SetSparse(true), "event_key"),
		active("platform", "streamer_id", "user_id", "status"))
	activities = collection("stream_activities",
		index("processed", "occurredAt", "_id"),
		index("channelID", "session_id", "processed", "expiresAt"),
		index("channelID", "session_id", "kind", "occurredAt", "_id"),
		ttl("expiresAt"),
		index("dashboardProcessed", "kind", "occurredAt", "_id"),
		index("channelID", "dashboardProcessed", "kind", "occurredAt"))
	aggregates = collection("stream_activity_aggregates",
		index("channelID", "session_id", "scope", "kind", "key", "-count", "_id"),
		index("channelID", "session_id", "scope", "kind", "-count", "_id"),
		index("channelID", "session_id", "scope", "bucket"),
		ttl("expiresAt"))
	dashboardDaily   = collection("dashboard_activity_dailies", index("channelID", "day", "kind"), ttl("expiresAt"))
	dashboardSummary = collection("dashboard_activity_summaries", index("nextRefreshAt", "leaseUntil"))
	insights         = collection("dashboard_insights", index("nextRefreshAt", "leaseUntil"), ttl("expiresAt"))
)
