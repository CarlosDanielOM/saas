package indexes

// dimabot/src/schemas/{raid_analytics,raid_session,follow_defense_action,
// follow_attack_log,follow_hate_raid_source,follow_relationship_ledger,
// temporary_moderator,moderation_decision,moderation_variation}.schema.ts
var (
	raidSummary = collection("raid_analytics_summaries", index("nextRefreshAt", "leaseUntil"))
	raidHistory = collection("raid_analytics_histories",
		index("channelID", "-occurredAt", "_id"),
		index("channelID", "direction", "peerID", "-occurredAt"),
		index("channelID", "direction", "followsComputedAt", "occurredAt"),
		index("channelID", "direction", "occurredAt", "_id"),
		ttl("expiresAt"))
	raidSessions  = collection("raid_sessions", index("channelID", "-startedAt"), ttl("purgeAt"))
	raidFollowers = collection("raid_followers",
		index("sessionID", "followedAt", "_id"),
		index("channelID", "followedAt"),
		index("sessionID", "userID"),
		ttl("purgeAt"))
	raidRequests = collection("raid_moderation_requests", index("status", "nextAttemptAt"), ttl("purgeAt"))
	actions      = collection("follow_defense_actions",
		index("channelID", "status", "nextAttemptAt", "createdAt"),
		index("status", "expiresAt"), index("auditPending"),
		index("raidSessionID", "followerID", "status"),
		ttl("purgeAt"))
	controls   = collection("follow_defense_controls", index("nextAllowedAt", "lastServedAt"))
	attackLogs = collection("follow_attack_logs",
		index("targetChannelID"), index("modeTriggered"), index("isRaid"), index("isHateRaid"),
		index("targetChannelID", "-createdAt"), index("raidInfo.raiderChannelID", "isHateRaid"))
	hateSources = collection("follow_hate_raid_sources",
		index("targetChannelID"), index("raiderChannelID"),
		unique("targetChannelID", "raiderChannelID"), index("targetChannelID", "-count"))
	follows = collection("follow_relationship_ledgers",
		index("platform"), index("follower_id"), index("followed_id"), index("mutual"), index("status"), index("last_event_at"),
		index("followed_id", "status"), index("followed_id", "mutual", "status"), index("follower_id", "status"),
		active("platform", "follower_id", "followed_id", "status"))
	moderators = collection("temporary_moderators",
		index("channelID"), index("userID"), index("expireTimestamp"), unique("channelID", "userID"))
	decisions = collection("moderation_decisions",
		ttl("expiresAt"), index("channelID", "-createdAt"), index("state", "deadline", "createdAt"),
		index("charge.status", "createdAt"), index("-createdAt", "-_id"), index("userID", "-createdAt", "-_id"))
	variationCaches = collection("moderation_variation_caches", ttl("expiresAt"))
	variationJobs   = collection("moderation_variation_jobs", index("state", "createdAt"), ttl("expiresAt"))
)
