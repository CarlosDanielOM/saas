package mongoindexes

import "strings"

func collectionFor(name string) (Collection, bool) {
	switch name {
	case "activity_logs":
		return activityLogsCollection(), true
	case "stream_activities":
		return streamActivitiesCollection(), true
	case "stream_activity_aggregates":
		return streamActivityAggregatesCollection(), true
	case "dashboard_activity_dailies":
		return dashboardActivityDailiesCollection(), true
	case "dashboard_activity_summaries":
		return dashboardActivitySummariesCollection(), true
	case "dashboard_insights":
		return dashboardInsightsCollection(), true
	case "domain_events":
		return domainEventsCollection(), true
	case "raid_analytics_histories":
		return raidAnalyticsHistoriesCollection(), true
	case "raid_analytics_summaries":
		return raidAnalyticsSummariesCollection(), true
	case "raid_sessions":
		return raidSessionsCollection(), true
	case "raid_followers":
		return raidFollowersCollection(), true
	case "raid_moderation_requests":
		return raidModerationRequestsCollection(), true
	case "raid_subscription_preferences":
		return raidSubscriptionPreferencesCollection(), true
	case "eventsubs":
		return eventsubsCollection(), true
	case "follow_defense_settings":
		return followDefenseSettingsCollection(), true
	case "follow_defense_actions":
		return followDefenseActionsCollection(), true
	case "follow_defense_controls":
		return followDefenseControlsCollection(), true
	case "follow_attack_logs":
		return followAttackLogsCollection(), true
	case "follow_hate_raid_sources":
		return followHateRaidSourcesCollection(), true
	case "follow_relationship_ledgers":
		return followRelationshipLedgersCollection(), true
	case "streamsessions":
		return streamSessionsCollection(), true
	case "stream_subscription_ledgers":
		return streamSubscriptionLedgersCollection(), true
	case "streamviewersnapshots":
		return streamViewerSnapshotsCollection(), true
	case "stream_participants":
		return streamParticipantsCollection(), true
	case "stream_markers":
		return streamMarkersCollection(), true
	case "channelstreamsummaries":
		return channelStreamSummariesCollection(), true
	case "channelaimemories":
		return channelAIMemoriesCollection(), true
	case "cliprecommendations":
		return clipRecommendationsCollection(), true
	case "cliprecommendationconfigs":
		return clipRecommendationConfigsCollection(), true
	case "stream_operations_receipts":
		return streamOperationsReceiptsCollection(), true
	case "stream_operations_reconciliations":
		return streamOperationsReconciliationsCollection(), true
	case "interaction_dispositions":
		return interactionDispositionsCollection(), true
	case "moderation_decisions":
		return moderationDecisionsCollection(), true
	case "moderation_variation_caches":
		return moderationVariationCachesCollection(), true
	case "moderation_variation_jobs":
		return moderationVariationJobsCollection(), true
	case "moderation_action_logs":
		return moderationActionLogsCollection(), true
	case "channel_moderation_settings":
		return channelModerationSettingsCollection(), true
	case "temporary_moderators":
		return temporaryModeratorsCollection(), true
	case "custom_timers":
		return customTimersCollection(), true
	case "commands":
		return commandsCollection(), true
	case "redemptionrewards":
		return redemptionRewardsCollection(), true
	case "pet_requests":
		return petRequestsCollection(), true
	case "pet_runtimes":
		return petRuntimesCollection(), true
	case "pet_settings":
		return petSettingsCollection(), true
	case "pet_readiness":
		return petReadinessCollection(), true
	case "channel_tts_settings":
		return channelTTSSettingsCollection(), true
	case "channel_fish_voice_favorites":
		return channelFishVoiceFavoritesCollection(), true
	case "oauth_sessions":
		return oauthSessionsCollection(), true
	case "goal_contributions":
		return goalContributionsCollection(), true
	case "duel_widgets":
		return duelWidgetsCollection(), true
	case "duel_results":
		return duelResultsCollection(), true
	case "duel_moderator_restores":
		return duelModeratorRestoresCollection(), true
	case "widget_channels":
		return widgetChannelsCollection(), true
	case "creditgifts":
		return creditGiftsCollection(), true
	case "tts_usage_pending":
		return ttsUsagePendingCollection(), true
	case "astvariables":
		return astVariablesCollection(), true
	case "mediaassets":
		return mediaAssetsCollection(), true
	case "usermedialibraryitems":
		return userMediaLibraryItemsCollection(), true
	case "referralcodes":
		return referralCodesCollection(), true
	case "random_user_settings":
		return randomUserSettingsCollection(), true
	case "roulette_channels":
		return rouletteChannelsCollection(), true
	case "ai_usage_receipts":
		return usageReceiptsCollection(), true
	case "ai_usage_dailies":
		return usageDailiesCollection(), true
	case "ai_usage_ledger_states":
		return usageLedgerStatesCollection(), true
	case "ai_usage_dashboards":
		return usageDashboardsCollection(), true
	default:
		return Collection{}, false
	}
}

func buildScope(caller string, names ...string) Scope {
	collections := make([]Collection, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		if coll, ok := collectionFor(name); ok {
			seen[name] = true
			collections = append(collections, coll)
		}
	}
	return Scope{Caller: caller, Collections: collections}
}

// ForCaller returns the exact Mongoose index contract for one worker/caller.
// Unknown callers and collections owned by an explicit worker setup path
// (roulette worker, domain event deliveries/checkpoints, receipt worker,
// cron intents, growth, reward reservations) intentionally return no shared
// work.
func ForCaller(caller string) Scope {
	if strings.HasPrefix(caller, "DomainEventsWorker:") {
		return buildScope(caller, "domain_events")
	}
	switch caller {
	case "dashboard-activity":
		return buildScope(caller,
			"stream_activities", "stream_activity_aggregates",
			"dashboard_activity_dailies", "dashboard_activity_summaries", "dashboard_insights",
			"streamsessions", "streamviewersnapshots", "domain_events",
		)
	case "raid-analytics":
		return buildScope(caller, "raid_analytics_histories", "raid_analytics_summaries", "domain_events")
	case "stream-activity":
		return buildScope(caller, "stream_activities", "stream_activity_aggregates", "streamsessions")
	case "stream-analytics", "StreamAnalyticsWorker", "stream_analytics":
		return buildScope(caller,
			"streamsessions", "stream_subscription_ledgers", "streamviewersnapshots",
			"stream_participants", "stream_markers", "stream_activities",
			"stream_operations_receipts", "stream_operations_reconciliations",
			"cliprecommendationconfigs", "eventsubs", "domain_events",
			"custom_timers", "redemptionrewards",
		)
	case "StreamMemoryWorker", "stream-memory":
		return buildScope(caller,
			"streamsessions", "streamviewersnapshots", "channelaimemories", "channelstreamsummaries",
		)
	case "goals", "goals-completion", "goals-events", "goals-custom-admission", "goals-custom-events", "twitch-goals":
		return buildScope(caller,
			"goal_contributions", "follow_relationship_ledgers", "stream_subscription_ledgers",
			"eventsubs", "domain_events",
		)
	case "duel-completion", "duel":
		return buildScope(caller, "duel_widgets", "duel_moderator_restores", "duel_results")
	case "widget-completion", "widgets", "widget-entitlement", "widget-event-effects", "widget-event-targets":
		return buildScope(caller, "widget_channels")
	case "credit-gifts":
		return buildScope(caller, "creditgifts")
	case "follow-defense-baseline":
		return buildScope(caller, "follow_relationship_ledgers", "streamsessions", "follow_attack_logs")
	case "raid-sessions":
		return buildScope(caller,
			"raid_sessions", "raid_followers", "raid_moderation_requests",
			"follow_defense_settings", "follow_defense_actions", "follow_defense_controls", "domain_events",
		)
	case "follow-defense-actions":
		return buildScope(caller,
			"follow_defense_actions", "follow_defense_controls", "follow_defense_settings",
			"follow_attack_logs", "raid_sessions", "raid_followers", "raid_moderation_requests",
		)
	case "follow-defense", "domain-events":
		return buildScope(caller,
			"follow_defense_settings", "eventsubs", "follow_defense_actions", "follow_defense_controls",
			"follow_attack_logs", "follow_hate_raid_sources", "follow_relationship_ledgers",
			"streamsessions", "raid_sessions", "raid_followers", "raid_moderation_requests", "domain_events",
		)
	case "FollowLedgerWorker", "follow-ledger":
		return buildScope(caller, "follow_relationship_ledgers")
	case "EventsubReconciliationWorker", "eventsub-reconciliation":
		return buildScope(caller, "eventsubs", "raid_subscription_preferences")
	case "SemanticModerationWorker", "semantic-moderation":
		return buildScope(caller,
			"moderation_decisions", "channel_moderation_settings", "moderation_variation_caches",
			"moderation_variation_jobs", "moderation_action_logs",
		)
	case "TemporaryRolesWorker", "temporary-roles":
		return buildScope(caller, "temporary_moderators")
	case "TimerWorker", "timer":
		return buildScope(caller,
			"custom_timers", "commands", "redemptionrewards", "astvariables", "activity_logs",
		)
	case "tts-usage":
		return buildScope(caller, "tts_usage_pending")
	case "ClipRecommendationsWorker", "vod-clip-recommender":
		return buildScope(caller, "cliprecommendations", "cliprecommendationconfigs")
	case "MediaOptimizeWorker", "media-optimize":
		return buildScope(caller, "mediaassets")
	case "AiUsageBackfillWorker", "ai-usage-backfill":
		return buildScope(caller,
			"ai_usage_receipts", "ai_usage_dailies", "ai_usage_ledger_states", "ai_usage_dashboards",
		)
	case "growth-commercial":
		return buildScope(caller, "ai_usage_receipts", "domain_events")
	case "PolarPlanProjection":
		return buildScope(caller,
			"ai_usage_receipts", "ai_usage_dailies", "ai_usage_ledger_states", "ai_usage_dashboards",
		)
	case "PolarBillingEvents":
		return buildScope(caller, "referralcodes")
	case "Availability":
		return buildScope(caller, "commands", "redemptionrewards")
	case "AST parser":
		return buildScope(caller,
			"astvariables", "usermedialibraryitems", "mediaassets", "random_user_settings",
			"temporary_moderators", "channel_tts_settings",
			"raid_sessions", "raid_followers", "raid_moderation_requests",
			"follow_defense_settings", "follow_defense_actions", "follow_defense_controls", "domain_events",
		)
	case "ASTActivity":
		return buildScope(caller, "activity_logs")
	case "Commands":
		return buildScope(caller, "commands")
	case "getFishVoiceFavorites", "setChannelFishVoice":
		return buildScope(caller, "channel_fish_voice_favorites", "channel_tts_settings")
	case "pets":
		return buildScope(caller,
			"pet_requests", "pet_runtimes", "pet_settings", "pet_readiness", "oauth_sessions", "channel_tts_settings",
		)
	case "roulette":
		return buildScope(caller, "roulette_channels")
	case "interaction_dispositions":
		return buildScope(caller, "interaction_dispositions")
	case "twitch-interactions":
		return buildScope(caller, "eventsubs")
	case "ChatAnnouncements":
		return buildScope(caller, "eventsubs", "commands", "domain_events")
	case "bits-rules":
		return buildScope(caller, "eventsubs")
	default:
		return Scope{Caller: caller}
	}
}

// AllCollections returns a fresh copy of every index-bearing collection in the
// catalog. It is used by offline contract tests and never by runtime setup.
func AllCollections() []Collection {
	names := []string{
		"activity_logs", "stream_activities", "stream_activity_aggregates",
		"dashboard_activity_dailies", "dashboard_activity_summaries", "dashboard_insights",
		"domain_events", "raid_analytics_histories", "raid_analytics_summaries",
		"raid_sessions", "raid_followers", "raid_moderation_requests",
		"raid_subscription_preferences", "eventsubs", "follow_defense_settings",
		"follow_defense_actions", "follow_defense_controls", "follow_attack_logs",
		"follow_hate_raid_sources", "follow_relationship_ledgers", "streamsessions",
		"stream_subscription_ledgers", "streamviewersnapshots", "stream_participants",
		"stream_markers", "channelstreamsummaries", "channelaimemories",
		"cliprecommendations", "cliprecommendationconfigs", "stream_operations_receipts",
		"stream_operations_reconciliations", "interaction_dispositions",
		"moderation_decisions", "moderation_variation_caches", "moderation_variation_jobs",
		"moderation_action_logs", "channel_moderation_settings", "temporary_moderators",
		"custom_timers", "commands", "redemptionrewards", "pet_requests", "pet_runtimes",
		"pet_settings", "pet_readiness", "channel_tts_settings", "channel_fish_voice_favorites",
		"oauth_sessions", "goal_contributions", "duel_widgets", "duel_results",
		"duel_moderator_restores", "widget_channels", "creditgifts", "tts_usage_pending",
		"astvariables", "mediaassets", "usermedialibraryitems", "referralcodes",
		"random_user_settings", "roulette_channels", "ai_usage_receipts",
		"ai_usage_dailies", "ai_usage_ledger_states", "ai_usage_dashboards",
	}
	return buildScope("", names...).Collections
}
