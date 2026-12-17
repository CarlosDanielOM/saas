package mongoindexes

import "go.mongodb.org/mongo-driver/v2/bson"

func activityLogsCollection() Collection {
	return collection("activity_logs",
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
		makeIndex(bson.D{key("at", -1), key("_id", -1)}),
		makeIndex(bson.D{key("channelID", 1), key("at", -1), key("_id", -1)}),
		makeIndex(bson.D{key("kind", 1), key("at", -1), key("_id", -1)}),
		makeIndex(bson.D{key("at", -1), key("_id", -1)},
			namedIndex("problems_at"),
			partialIndex(bson.D{{Key: "outcome", Value: bson.D{{Key: "$in", Value: bson.A{"skipped", "blocked", "failed"}}}}}),
		),
		makeIndex(bson.D{key("actorID", 1), key("at", -1), key("_id", -1)},
			partialIndex(bson.D{{Key: "actorID", Value: bson.D{{Key: "$gt", Value: ""}}}}),
		),
		makeIndex(bson.D{key("actorLogin", 1), key("at", -1), key("_id", -1)},
			partialIndex(bson.D{{Key: "actorLogin", Value: bson.D{{Key: "$gt", Value: ""}}}}),
		),
	)
}

func streamActivitiesCollection() Collection {
	return collection("stream_activities",
		makeIndex(bson.D{key("processed", 1), key("occurredAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("processed", 1), key("expiresAt", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("kind", 1), key("occurredAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
		makeIndex(bson.D{key("dashboardProcessed", 1), key("kind", 1), key("occurredAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("dashboardProcessed", 1), key("kind", 1), key("occurredAt", 1)}),
	)
}

func streamActivityAggregatesCollection() Collection {
	return collection("stream_activity_aggregates",
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("scope", 1), key("kind", 1), key("key", 1), key("count", -1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("scope", 1), key("kind", 1), key("count", -1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("scope", 1), key("bucket", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func dashboardActivityDailiesCollection() Collection {
	return collection("dashboard_activity_dailies",
		makeIndex(bson.D{key("channelID", 1), key("day", 1), key("kind", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func dashboardActivitySummariesCollection() Collection {
	return collection("dashboard_activity_summaries",
		makeIndex(bson.D{key("nextRefreshAt", 1), key("leaseUntil", 1)}),
	)
}

func dashboardInsightsCollection() Collection {
	return collection("dashboard_insights",
		makeIndex(bson.D{key("nextRefreshAt", 1), key("leaseUntil", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func domainEventsCollection() Collection {
	indexes := []Index{
		makeIndex(bson.D{key("type", 1)}),
		makeIndex(bson.D{key("topic", 1)}),
		makeIndex(bson.D{key("ownerUserId", 1)}),
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("eventKey", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("source", 1), key("sourceEventId", 1), key("type", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("topic", 1), key("_id", 1)}),
		makeIndex(bson.D{key("topic", 1), key("source", 1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("source", 1), key("type", 1), key("occurredAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("topic", 1), key("occurredAt", -1), key("_id", -1)}),
	}
	for _, field := range []string{"user_id", "chatter_user_id", "from_broadcaster_user_id", "requester_user_id"} {
		path := "payload.event." + field
		indexes = append(indexes, makeIndex(
			bson.D{key(path, 1), key("occurredAt", -1), key("_id", -1)},
			partialIndex(bson.D{
				{Key: "topic", Value: "channel"},
				{Key: path, Value: bson.D{{Key: "$type", Value: "string"}}},
			}),
		))
	}
	indexes = append(indexes,
		makeIndex(bson.D{key("dispatchPending", 1), key("_id", 1)},
			partialIndex(bson.D{{Key: "dispatchPending", Value: true}}),
		),
		makeIndex(bson.D{key("topic", 1), key("metadata.durableChatHandled", 1), key("_id", 1)},
			partialIndex(bson.D{{Key: "metadata.durableChatHandled", Value: true}}),
		),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
	return collection("domain_events", indexes...)
}

func raidAnalyticsHistoriesCollection() Collection {
	return collection("raid_analytics_histories",
		makeIndex(bson.D{key("channelID", 1), key("occurredAt", -1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("direction", 1), key("peerID", 1), key("occurredAt", -1)}),
		makeIndex(bson.D{key("channelID", 1), key("direction", 1), key("followsComputedAt", 1), key("occurredAt", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("direction", 1), key("occurredAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func raidAnalyticsSummariesCollection() Collection {
	return collection("raid_analytics_summaries",
		makeIndex(bson.D{key("nextRefreshAt", 1), key("leaseUntil", 1)}),
	)
}

func raidSessionsCollection() Collection {
	return collection("raid_sessions",
		makeIndex(bson.D{key("channelID", 1), key("startedAt", -1)}),
		makeIndex(bson.D{key("purgeAt", 1)}, ttlIndex(0)),
	)
}

func raidFollowersCollection() Collection {
	return collection("raid_followers",
		makeIndex(bson.D{key("sessionID", 1), key("followedAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("followedAt", 1)}),
		makeIndex(bson.D{key("sessionID", 1), key("userID", 1)}),
		makeIndex(bson.D{key("purgeAt", 1)}, ttlIndex(0)),
	)
}

func raidModerationRequestsCollection() Collection {
	return collection("raid_moderation_requests",
		makeIndex(bson.D{key("status", 1), key("nextAttemptAt", 1)}),
		makeIndex(bson.D{key("purgeAt", 1)}, ttlIndex(0)),
	)
}

func raidSubscriptionPreferencesCollection() Collection {
	return collection("raid_subscription_preferences",
		makeIndex(bson.D{key("channelID", 1), key("direction", 1)}, uniqueIndex()),
	)
}

func eventsubsCollection() Collection {
	return collection("eventsubs",
		makeIndex(bson.D{key("channelID", 1), key("type", 1)}),
		makeIndex(bson.D{key("id", 1)}),
	)
}

func followDefenseSettingsCollection() Collection {
	return collection("follow_defense_settings",
		makeIndex(bson.D{key("channelID", 1)}, uniqueIndex()),
	)
}

func followDefenseActionsCollection() Collection {
	return collection("follow_defense_actions",
		makeIndex(bson.D{key("channelID", 1), key("status", 1), key("nextAttemptAt", 1), key("createdAt", 1)}),
		makeIndex(bson.D{key("status", 1), key("expiresAt", 1)}),
		makeIndex(bson.D{key("auditPending", 1)}),
		makeIndex(bson.D{key("raidSessionID", 1), key("followerID", 1), key("status", 1)}),
		makeIndex(bson.D{key("purgeAt", 1)}, ttlIndex(0)),
	)
}

func followDefenseControlsCollection() Collection {
	return collection("follow_defense_controls",
		makeIndex(bson.D{key("nextAllowedAt", 1), key("lastServedAt", 1)}),
	)
}

func followAttackLogsCollection() Collection {
	return collection("follow_attack_logs",
		makeIndex(bson.D{key("targetChannelID", 1)}),
		makeIndex(bson.D{key("modeTriggered", 1)}),
		makeIndex(bson.D{key("isRaid", 1)}),
		makeIndex(bson.D{key("isHateRaid", 1)}),
		makeIndex(bson.D{key("targetChannelID", 1), key("createdAt", -1)}),
		makeIndex(bson.D{key("raidInfo.raiderChannelID", 1), key("isHateRaid", 1)}),
	)
}

func followHateRaidSourcesCollection() Collection {
	return collection("follow_hate_raid_sources",
		makeIndex(bson.D{key("targetChannelID", 1)}),
		makeIndex(bson.D{key("raiderChannelID", 1)}),
		makeIndex(bson.D{key("targetChannelID", 1), key("raiderChannelID", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("targetChannelID", 1), key("count", -1)}),
	)
}

func followRelationshipLedgersCollection() Collection {
	return collection("follow_relationship_ledgers",
		makeIndex(bson.D{key("platform", 1)}),
		makeIndex(bson.D{key("follower_id", 1)}),
		makeIndex(bson.D{key("followed_id", 1)}),
		makeIndex(bson.D{key("mutual", 1)}),
		makeIndex(bson.D{key("status", 1)}),
		makeIndex(bson.D{key("last_event_at", 1)}),
		makeIndex(bson.D{key("followed_id", 1), key("status", 1)}),
		makeIndex(bson.D{key("followed_id", 1), key("mutual", 1), key("status", 1)}),
		makeIndex(bson.D{key("follower_id", 1), key("status", 1)}),
		makeIndex(bson.D{key("platform", 1), key("follower_id", 1), key("followed_id", 1), key("status", 1)},
			uniqueIndex(),
			partialIndex(bson.D{{Key: "status", Value: "active"}}),
		),
	)
}

func streamSessionsCollection() Collection {
	return collection("streamsessions",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("stream_id", 1)}),
		makeIndex(bson.D{key("started_at", 1)}),
		makeIndex(bson.D{key("ended_at", 1)}),
		makeIndex(bson.D{key("status", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("started_at", -1)}),
		makeIndex(bson.D{key("channelID", 1), key("started_at", -1), key("ended_at", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("stream_id", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("channelID", 1), key("ended_at", 1)},
			uniqueIndex(),
			partialIndex(bson.D{{Key: "ended_at", Value: nil}}),
		),
	)
}

func streamSubscriptionLedgersCollection() Collection {
	return collection("stream_subscription_ledgers",
		makeIndex(bson.D{key("platform", 1)}),
		makeIndex(bson.D{key("streamer_id", 1)}),
		makeIndex(bson.D{key("user_id", 1)}),
		makeIndex(bson.D{key("sub_tier_normalized", 1)}),
		makeIndex(bson.D{key("status", 1)}),
		makeIndex(bson.D{key("last_event_at", 1)}),
		makeIndex(bson.D{key("streamer_id", 1), key("status", 1)}),
		makeIndex(bson.D{key("platform", 1), key("streamer_id", 1), key("user_id", 1), key("last_event_at", -1)}),
		makeIndex(bson.D{key("event_key", 1)}, uniqueIndex(), sparseIndex()),
		makeIndex(bson.D{key("platform", 1), key("streamer_id", 1), key("user_id", 1), key("status", 1)},
			uniqueIndex(),
			partialIndex(bson.D{{Key: "status", Value: "active"}}),
		),
	)
}

func streamViewerSnapshotsCollection() Collection {
	return collection("streamviewersnapshots",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("session_id", 1)}),
		makeIndex(bson.D{key("stream_id", 1)}),
		makeIndex(bson.D{key("captured_at", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("captured_at", -1)}),
		makeIndex(bson.D{key("session_id", 1), key("captured_at", 1)}),
	)
}

func streamParticipantsCollection() Collection {
	return collection("stream_participants",
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("bucket", 1), key("user_id", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func streamMarkersCollection() Collection {
	return collection("stream_markers",
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("key", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("occurredAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("session_id", 1), key("kind", 1), key("occurredAt", 1), key("_id", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func channelStreamSummariesCollection() Collection {
	return collection("channelstreamsummaries",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("stream_session_id", 1)}),
		makeIndex(bson.D{key("started_at", 1)}),
		makeIndex(bson.D{key("ended_at", 1)}),
		makeIndex(bson.D{key("status", 1)}),
		makeIndex(bson.D{key("source", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("stream_session_id", 1), key("source", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("channelID", 1), key("ended_at", -1)}),
		makeIndex(bson.D{key("status", 1), key("created_at", -1)}),
	)
}

func channelAIMemoriesCollection() Collection {
	return collection("channelaimemories",
		makeIndex(bson.D{key("channelID", 1), key("status", 1), key("type", 1)}),
		makeIndex(bson.D{key("qdrantPointID", 1)}, uniqueIndex(), sparseIndex()),
		makeIndex(bson.D{key("channelID", 1), key("fingerprint", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("channelID", 1), key("updatedAt", -1)}),
		makeIndex(bson.D{key("channelID", 1), key("subject.username", 1), key("type", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("subject.userID", 1), key("status", 1), key("type", 1)}),
	)
}

func clipRecommendationsCollection() Collection {
	return collection("cliprecommendations",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("sessionID", 1)}),
		makeIndex(bson.D{key("streamID", 1)}),
		makeIndex(bson.D{key("source", 1)}),
		makeIndex(bson.D{key("status", 1)}),
		makeIndex(bson.D{key("billingStatus", 1)}),
		makeIndex(bson.D{key("billingNextRetryAt", 1)}),
		makeIndex(bson.D{key("notificationStatus", 1)}),
		makeIndex(bson.D{key("notificationNextRetryAt", 1)}),
		makeIndex(bson.D{key("previewCleanupPending", 1)}),
		makeIndex(bson.D{key("candidates.status", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("created_at", -1)}),
		makeIndex(bson.D{key("channelID", 1), key("sessionID", 1), key("source", 1)}),
		makeIndex(bson.D{key("status", 1), key("created_at", 1)}),
		makeIndex(bson.D{key("queueJobID", 1)}, uniqueIndex(), sparseIndex()),
	)
}

func clipRecommendationConfigsCollection() Collection {
	return collection("cliprecommendationconfigs",
		makeIndex(bson.D{key("channelID", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("autoAnalyzeEnabled", 1)}),
	)
}

func streamOperationsReceiptsCollection() Collection {
	return collection("stream_operations_receipts",
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func streamOperationsReconciliationsCollection() Collection {
	return collection("stream_operations_reconciliations",
		makeIndex(bson.D{key("pending", 1), key("nextAttemptAt", 1), key("leaseUntil", 1)}),
	)
}

func interactionDispositionsCollection() Collection {
	return collection("interaction_dispositions",
		makeIndex(bson.D{key("at", 1)}, ttlIndex(100*86400)),
		makeIndex(bson.D{key("channelID", 1)}),
	)
}

func moderationDecisionsCollection() Collection {
	return collection("moderation_decisions",
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
		makeIndex(bson.D{key("channelID", 1), key("createdAt", -1)}),
		makeIndex(bson.D{key("state", 1), key("deadline", 1), key("createdAt", 1)}),
		makeIndex(bson.D{key("charge.status", 1), key("createdAt", 1)}),
		makeIndex(bson.D{key("createdAt", -1), key("_id", -1)}),
		makeIndex(bson.D{key("userID", 1), key("createdAt", -1), key("_id", -1)}),
	)
}

func moderationVariationCachesCollection() Collection {
	return collection("moderation_variation_caches",
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func moderationVariationJobsCollection() Collection {
	return collection("moderation_variation_jobs",
		makeIndex(bson.D{key("state", 1), key("createdAt", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func moderationActionLogsCollection() Collection {
	return collection("moderation_action_logs",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("createdAt", 1)}, ttlIndex(30*86400)),
	)
}

func channelModerationSettingsCollection() Collection {
	return collection("channel_moderation_settings",
		makeIndex(bson.D{key("channelID", 1)}, uniqueIndex()),
	)
}

func temporaryModeratorsCollection() Collection {
	return collection("temporary_moderators",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("userID", 1)}),
		makeIndex(bson.D{key("expireTimestamp", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("userID", 1)}, uniqueIndex()),
	)
}

func customTimersCollection() Collection {
	return collection("custom_timers",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("name", 1)}, uniqueIndex()),
	)
}

func commandsCollection() Collection {
	return collection("commands",
		makeIndex(bson.D{key("availability.nextAt", 1)}, sparseIndex()),
	)
}

func redemptionRewardsCollection() Collection {
	return collection("redemptionrewards",
		makeIndex(bson.D{key("availability.nextAt", 1)}, sparseIndex()),
	)
}

func petRequestsCollection() Collection {
	return collection("pet_requests",
		makeIndex(bson.D{key("ownerId", 1), key("origin.kind", 1), key("origin.id", 1), key("actionKey", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("status", 1), key("phaseDeadline", 1)}),
		makeIndex(bson.D{key("ownerId", 1), key("status", 1), key("createdAt", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func petRuntimesCollection() Collection {
	return collection("pet_runtimes",
		makeIndex(bson.D{key("tokenHash", 1)},
			uniqueIndex(),
			partialIndex(bson.D{{Key: "tokenHash", Value: bson.D{{Key: "$type", Value: "string"}}}}),
		),
		makeIndex(bson.D{key("lease.expiresAt", 1)}),
	)
}

func petSettingsCollection() Collection {
	return collection("pet_settings",
		makeIndex(bson.D{key("userId", 1)}, uniqueIndex()),
	)
}

func petReadinessCollection() Collection {
	return collection("pet_readiness",
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func channelTTSSettingsCollection() Collection {
	return collection("channel_tts_settings",
		makeIndex(bson.D{key("channelID", 1)}, uniqueIndex()),
	)
}

func channelFishVoiceFavoritesCollection() Collection {
	return collection("channel_fish_voice_favorites",
		makeIndex(bson.D{key("channelID", 1)}, uniqueIndex()),
	)
}

func oauthSessionsCollection() Collection {
	return collection("oauth_sessions",
		makeIndex(bson.D{key("grant_id", 1)}),
		makeIndex(bson.D{key("user_id", 1)}),
		makeIndex(bson.D{key("expires_at", 1)}, ttlIndex(0)),
	)
}

func goalContributionsCollection() Collection {
	return collection("goal_contributions",
		makeIndex(bson.D{key("channel", 1), key("goal", 1), key("occurredAt", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func duelWidgetsCollection() Collection {
	return collection("duel_widgets",
		makeIndex(bson.D{key("dueAt", 1)}),
	)
}

func duelResultsCollection() Collection {
	return collection("duel_results",
		makeIndex(bson.D{key("channel", 1), key("winner", 1), key("loser", 1)}),
	)
}

func duelModeratorRestoresCollection() Collection {
	return collection("duel_moderator_restores",
		makeIndex(bson.D{key("dueAt", 1)}),
	)
}

func widgetChannelsCollection() Collection {
	return collection("widget_channels",
		makeIndex(bson.D{key("dueAt", 1)}),
	)
}

func creditGiftsCollection() Collection {
	return collection("creditgifts",
		makeIndex(bson.D{key("nextAttemptAt", 1), key("leaseUntil", 1)}),
		makeIndex(bson.D{key("checkoutId", 1)}),
	)
}

func ttsUsagePendingCollection() Collection {
	return collection("tts_usage_pending",
		makeIndex(bson.D{key("entryId", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("nextAttemptAt", 1)}),
	)
}

func astVariablesCollection() Collection {
	return collection("astvariables",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("scopeType", 1), key("scopeName", 1), key("userId", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("channelID", 1), key("scopeType", 1), key("scopeName", 1), key("userLogin", 1)}, uniqueIndex()),
	)
}

func mediaAssetsCollection() Collection {
	return collection("mediaassets",
		makeIndex(bson.D{key("legacyTriggerFileID", 1)}),
		makeIndex(bson.D{key("ownerUserID", 1)}),
		makeIndex(bson.D{key("ownerChannelID", 1)}),
		makeIndex(bson.D{key("mediaType", 1)}),
		makeIndex(bson.D{key("s3Key", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("scope", 1)}),
		makeIndex(bson.D{key("marketplaceStatus", 1)}),
		makeIndex(bson.D{key("thumbnailAssetID", 1)}),
		makeIndex(bson.D{key("thumbnailStatus", 1)}),
		makeIndex(bson.D{key("deletedAt", 1)}),
		makeIndex(bson.D{key("scope", 1), key("marketplaceStatus", 1), key("mediaType", 1), key("createdAt", -1)}),
		makeIndex(bson.D{key("optimize.status", 1), key("optimize.nextAttemptAt", 1), key("createdAt", -1)}),
		makeIndex(bson.D{key("deletion.requestedAt", 1)}, sparseIndex()),
	)
}

func userMediaLibraryItemsCollection() Collection {
	return collection("usermedialibraryitems",
		makeIndex(bson.D{key("channelID", 1)}),
		makeIndex(bson.D{key("assetID", 1)}),
		makeIndex(bson.D{key("assetScope", 1)}),
		makeIndex(bson.D{key("mediaType", 1)}),
		makeIndex(bson.D{key("isActive", 1)}),
		makeIndex(bson.D{key("deletedAt", 1)}),
		makeIndex(bson.D{key("channelID", 1), key("assetID", 1), key("isActive", 1)},
			uniqueIndex(),
			partialIndex(bson.D{{Key: "isActive", Value: true}}),
		),
	)
}

func referralCodesCollection() Collection {
	return collection("referralcodes",
		makeIndex(bson.D{key("code", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("owner", 1)}),
		makeIndex(bson.D{key("owner", 1), key("createdAt", -1)}),
	)
}

func randomUserSettingsCollection() Collection {
	return collection("random_user_settings",
		makeIndex(bson.D{key("channelID", 1)}, uniqueIndex()),
	)
}

func rouletteChannelsCollection() Collection {
	return collection("roulette_channels",
		makeIndex(bson.D{key("dueAt", 1)}),
		makeIndex(bson.D{key("actionDueAt", 1)}),
	)
}

func usageReceiptsCollection() Collection {
	indexes := []Index{
		makeIndex(bson.D{key("channelID", 1), key("customerId", 1), key("entryId", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("channelID", 1), key("customerId", 1), key("occurredAt", -1), key("entryId", -1)}),
		makeIndex(bson.D{key("channelID", 1), key("customerId", 1), key("category", 1), key("occurredAt", -1), key("entryId", -1)}),
	}
	for _, field := range []string{"source", "resourceId", "requestId", "entryKind", "adjustmentType"} {
		indexes = append(indexes, makeIndex(bson.D{
			key("channelID", 1), key("customerId", 1), key(field, 1), key("occurredAt", -1), key("entryId", -1),
		}))
	}
	indexes = append(indexes,
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
		makeIndex(bson.D{key("occurredAt", -1), key("entryId", -1)}),
		makeIndex(bson.D{key("category", 1), key("occurredAt", -1), key("entryId", -1)}),
		makeIndex(bson.D{key("actorId", 1), key("occurredAt", -1), key("entryId", -1)},
			partialIndex(bson.D{{Key: "actorId", Value: bson.D{{Key: "$type", Value: "string"}}}}),
		),
	)
	return collection("ai_usage_receipts", indexes...)
}

func usageDailiesCollection() Collection {
	return collection("ai_usage_dailies",
		makeIndex(bson.D{key("channelID", 1), key("customerId", 1), key("date", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}

func usageLedgerStatesCollection() Collection {
	return collection("ai_usage_ledger_states",
		makeIndex(bson.D{key("channelID", 1), key("customerId", 1)}, uniqueIndex()),
	)
}

func usageDashboardsCollection() Collection {
	return collection("ai_usage_dashboards",
		makeIndex(bson.D{key("key", 1)}, uniqueIndex()),
		makeIndex(bson.D{key("channelID", 1), key("customerId", 1)}),
		makeIndex(bson.D{key("dirty", 1), key("refreshedAt", 1)}),
		makeIndex(bson.D{key("expiresAt", 1)}, ttlIndex(0)),
	)
}
