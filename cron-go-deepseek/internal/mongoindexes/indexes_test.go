package mongoindexes

import (
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func requireCollection(t *testing.T, collections []Collection, name string) Collection {
	t.Helper()
	for _, coll := range collections {
		if coll.Name == name {
			return coll
		}
	}
	t.Fatalf("collection %q missing from scope", name)
	return Collection{}
}

func requireIndex(t *testing.T, coll Collection, name string) Index {
	t.Helper()
	for _, index := range coll.Indexes {
		if index.Name == name {
			return index
		}
	}
	t.Fatalf("collection %q missing index %q", coll.Name, name)
	return Index{}
}

func requireKeys(t *testing.T, index Index, want bson.D) {
	t.Helper()
	if !reflect.DeepEqual(index.Keys, want) {
		t.Fatalf("%s keys = %#v, want %#v", index.Name, index.Keys, want)
	}
}

func requirePartial(t *testing.T, index Index, want bson.D) {
	t.Helper()
	if !reflect.DeepEqual(index.PartialFilterExpression, want) {
		t.Fatalf("%s partial filter = %#v, want %#v", index.Name, index.PartialFilterExpression, want)
	}
}

func requireTTL(t *testing.T, index Index, want int32) {
	t.Helper()
	if index.ExpireAfterSeconds == nil || *index.ExpireAfterSeconds != want {
		t.Fatalf("%s TTL = %v, want %d", index.Name, index.ExpireAfterSeconds, want)
	}
}

func TestForCallerScopedContracts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		caller string
		want   []string
	}{
		{caller: "raid-analytics", want: []string{"raid_analytics_histories", "raid_analytics_summaries", "domain_events"}},
		{caller: "stream-activity", want: []string{"stream_activities", "stream_activity_aggregates", "streamsessions"}},
		{caller: "dashboard-activity", want: []string{"stream_activities", "stream_activity_aggregates", "dashboard_activity_dailies", "dashboard_activity_summaries", "dashboard_insights", "streamsessions", "streamviewersnapshots", "domain_events"}},
		{caller: "StreamMemoryWorker", want: []string{"streamsessions", "streamviewersnapshots", "channelaimemories", "channelstreamsummaries"}},
		{caller: "TemporaryRolesWorker", want: []string{"temporary_moderators"}},
		{caller: "TimerWorker", want: []string{"custom_timers", "commands", "redemptionrewards", "astvariables", "activity_logs"}},
		{caller: "ClipRecommendationsWorker", want: []string{"cliprecommendations", "cliprecommendationconfigs"}},
		{caller: "AiUsageBackfillWorker", want: []string{"ai_usage_receipts", "ai_usage_dailies", "ai_usage_ledger_states", "ai_usage_dashboards"}},
		{caller: "DomainEventsWorker:dispatcher", want: []string{"domain_events"}},
		{caller: "DomainEventsWorker:raid-history-v1", want: []string{"domain_events"}},
		{caller: "AST parser", want: []string{"astvariables", "usermedialibraryitems", "mediaassets", "random_user_settings", "temporary_moderators", "channel_tts_settings", "raid_sessions", "raid_followers", "raid_moderation_requests", "follow_defense_settings", "follow_defense_actions", "follow_defense_controls", "domain_events"}},
		{caller: "pets", want: []string{"pet_requests", "pet_runtimes", "pet_settings", "pet_readiness", "oauth_sessions", "channel_tts_settings"}},
		{caller: "goals-completion", want: []string{"goal_contributions", "follow_relationship_ledgers", "stream_subscription_ledgers", "eventsubs", "domain_events"}},
		{caller: "UnknownWorker"},
		{caller: "roulette-actions"},
		{caller: "roulette-worker"},
		{caller: "AiUsageReceiptsWorker"},
		{caller: "growth-delivery"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.caller, func(t *testing.T) {
			t.Parallel()
			scope := ForCaller(test.caller)
			got := make([]string, len(scope.Collections))
			for index, coll := range scope.Collections {
				got[index] = coll.Name
			}
			if len(test.want) == 0 {
				if len(got) != 0 {
					t.Fatalf("ForCaller(%q) collections = %v, want empty", test.caller, got)
				}
				return
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("ForCaller(%q) collections = %v, want %v", test.caller, got, test.want)
			}
		})
	}
}

func TestScopedExactSchemaIndexes(t *testing.T) {
	t.Parallel()

	activity := requireCollection(t, ForCaller("dashboard-activity").Collections, "streamsessions")
	historyKeys := requireIndex(t, activity, "channelID_1_stream_id_1")
	if !historyKeys.Unique || historyKeys.Sparse || len(historyKeys.PartialFilterExpression) != 0 {
		t.Fatalf("streamsessions channelID_1_stream_id_1 = %#v", historyKeys)
	}
	live := requireIndex(t, activity, "channelID_1_ended_at_1")
	if !live.Unique || !reflect.DeepEqual(live.PartialFilterExpression, bson.D{{Key: "ended_at", Value: nil}}) {
		t.Fatalf("streamsessions live partial unique = %#v", live)
	}
	for _, name := range []string{"channelID_1", "stream_id_1", "started_at_1", "ended_at_1", "status_1", "channelID_1_started_at_-1", "channelID_1_started_at_-1_ended_at_1"} {
		requireIndex(t, activity, name)
	}

	subs := requireCollection(t, ForCaller("stream-analytics").Collections, "stream_subscription_ledgers")
	eventKey := requireIndex(t, subs, "event_key_1")
	if !eventKey.Unique || !eventKey.Sparse {
		t.Fatalf("event_key_1 = %#v, want unique sparse", eventKey)
	}
	activeSub := requireIndex(t, subs, "platform_1_streamer_id_1_user_id_1_status_1")
	if !activeSub.Unique || !reflect.DeepEqual(activeSub.PartialFilterExpression, bson.D{{Key: "status", Value: "active"}}) {
		t.Fatalf("stream_subscription_ledgers active partial unique = %#v", activeSub)
	}
	for _, name := range []string{"platform_1", "streamer_id_1", "user_id_1", "sub_tier_normalized_1", "status_1", "last_event_at_1", "streamer_id_1_status_1", "platform_1_streamer_id_1_user_id_1_last_event_at_-1"} {
		requireIndex(t, subs, name)
	}

	follows := requireCollection(t, ForCaller("follow-ledger").Collections, "follow_relationship_ledgers")
	activeFollow := requireIndex(t, follows, "platform_1_follower_id_1_followed_id_1_status_1")
	if !activeFollow.Unique || !reflect.DeepEqual(activeFollow.PartialFilterExpression, bson.D{{Key: "status", Value: "active"}}) {
		t.Fatalf("follow_relationship_ledgers active partial unique = %#v", activeFollow)
	}
	for _, name := range []string{"platform_1", "follower_id_1", "followed_id_1", "mutual_1", "status_1", "last_event_at_1", "followed_id_1_status_1", "followed_id_1_mutual_1_status_1", "follower_id_1_status_1"} {
		requireIndex(t, follows, name)
	}

	summaries := requireCollection(t, ForCaller("StreamMemoryWorker").Collections, "channelstreamsummaries")
	summaryUnique := requireIndex(t, summaries, "channelID_1_stream_session_id_1_source_1")
	if !summaryUnique.Unique {
		t.Fatalf("channelstreamsummaries unique = %#v", summaryUnique)
	}
	for _, name := range []string{"channelID_1", "stream_session_id_1", "started_at_1", "ended_at_1", "status_1", "source_1", "channelID_1_ended_at_-1", "status_1_created_at_-1"} {
		requireIndex(t, summaries, name)
	}

	memories := requireCollection(t, ForCaller("StreamMemoryWorker").Collections, "channelaimemories")
	requireIndex(t, memories, "channelID_1_status_1_type_1")
	point := requireIndex(t, memories, "qdrantPointID_1")
	if !point.Unique || !point.Sparse {
		t.Fatalf("channelaimemories qdrantPointID_1 = %#v", point)
	}
	fingerprint := requireIndex(t, memories, "channelID_1_fingerprint_1")
	if !fingerprint.Unique {
		t.Fatalf("channelaimemories fingerprint unique = %#v", fingerprint)
	}
	requireIndex(t, memories, "channelID_1_updatedAt_-1")
	requireIndex(t, memories, "channelID_1_subject.username_1_type_1")
	requireIndex(t, memories, "channelID_1_subject.userID_1_status_1_type_1")

	raids := requireCollection(t, ForCaller("raid-analytics").Collections, "raid_analytics_histories")
	for _, name := range []string{
		"channelID_1_occurredAt_-1__id_1",
		"channelID_1_direction_1_peerID_1_occurredAt_-1",
		"channelID_1_direction_1_followsComputedAt_1_occurredAt_1",
		"channelID_1_direction_1_occurredAt_1__id_1",
	} {
		requireIndex(t, raids, name)
	}
	requireTTL(t, requireIndex(t, raids, "expiresAt_1"), 0)
	requireKeys(t, requireIndex(t, requireCollection(t, ForCaller("raid-analytics").Collections, "raid_analytics_summaries"), "nextRefreshAt_1_leaseUntil_1"),
		bson.D{key("nextRefreshAt", 1), key("leaseUntil", 1)})

	hate := requireCollection(t, ForCaller("follow-defense").Collections, "follow_hate_raid_sources")
	if !requireIndex(t, hate, "targetChannelID_1_raiderChannelID_1").Unique {
		t.Fatal("follow_hate_raid_sources unique compound missing")
	}
	requireIndex(t, hate, "targetChannelID_1")
	requireIndex(t, hate, "raiderChannelID_1")
	requireIndex(t, hate, "targetChannelID_1_count_-1")

	clips := requireCollection(t, ForCaller("ClipRecommendationsWorker").Collections, "cliprecommendations")
	queue := requireIndex(t, clips, "queueJobID_1")
	if !queue.Unique || !queue.Sparse {
		t.Fatalf("cliprecommendations queueJobID_1 = %#v", queue)
	}
	for _, name := range []string{
		"channelID_1", "sessionID_1", "streamID_1", "source_1", "status_1", "billingStatus_1",
		"billingNextRetryAt_1", "notificationStatus_1", "notificationNextRetryAt_1",
		"previewCleanupPending_1", "candidates.status_1", "channelID_1_created_at_-1",
		"channelID_1_sessionID_1_source_1", "status_1_created_at_1",
	} {
		requireIndex(t, clips, name)
	}
	clipConfigs := requireCollection(t, ForCaller("ClipRecommendationsWorker").Collections, "cliprecommendationconfigs")
	if !requireIndex(t, clipConfigs, "channelID_1").Unique {
		t.Fatal("cliprecommendationconfigs unique channelID missing")
	}
	requireIndex(t, clipConfigs, "autoAnalyzeEnabled_1")

	streams := requireCollection(t, ForCaller("stream-analytics").Collections, "stream_participants")
	if !requireIndex(t, streams, "channelID_1_session_id_1_bucket_1_user_id_1").Unique {
		t.Fatal("stream_participants unique missing")
	}
	requireTTL(t, requireIndex(t, streams, "expiresAt_1"), 0)
	markers := requireCollection(t, ForCaller("stream-analytics").Collections, "stream_markers")
	if !requireIndex(t, markers, "channelID_1_session_id_1_key_1").Unique {
		t.Fatal("stream_markers unique missing")
	}
	requireIndex(t, markers, "channelID_1_session_id_1_occurredAt_1__id_1")
	requireIndex(t, markers, "channelID_1_session_id_1_kind_1_occurredAt_1__id_1")
	requireTTL(t, requireIndex(t, markers, "expiresAt_1"), 0)

	asts := requireCollection(t, ForCaller("AST parser").Collections, "astvariables")
	requireIndex(t, asts, "channelID_1")
	if !requireIndex(t, asts, "channelID_1_scopeType_1_scopeName_1_userId_1").Unique {
		t.Fatal("astvariables userId unique missing")
	}
	if !requireIndex(t, asts, "channelID_1_scopeType_1_scopeName_1_userLogin_1").Unique {
		t.Fatal("astvariables userLogin unique missing")
	}

	roles := requireCollection(t, ForCaller("TemporaryRolesWorker").Collections, "temporary_moderators")
	if !requireIndex(t, roles, "channelID_1_userID_1").Unique {
		t.Fatal("temporary_moderators unique missing")
	}
	requireIndex(t, roles, "channelID_1")
	requireIndex(t, roles, "userID_1")
	requireIndex(t, roles, "expireTimestamp_1")

	timers := requireCollection(t, ForCaller("TimerWorker").Collections, "custom_timers")
	if !requireIndex(t, timers, "channelID_1_name_1").Unique {
		t.Fatal("custom_timers unique missing")
	}
	requireIndex(t, timers, "channelID_1")
	commands := requireCollection(t, ForCaller("TimerWorker").Collections, "commands")
	requireIndex(t, commands, "availability.nextAt_1")
	rewards := requireCollection(t, ForCaller("TimerWorker").Collections, "redemptionrewards")
	requireIndex(t, rewards, "availability.nextAt_1")

	pets := requireCollection(t, ForCaller("pets").Collections, "pet_requests")
	if !requireIndex(t, pets, "ownerId_1_origin.kind_1_origin.id_1_actionKey_1").Unique {
		t.Fatal("pet_requests unique missing")
	}
	requireIndex(t, pets, "status_1_phaseDeadline_1")
	requireIndex(t, pets, "ownerId_1_status_1_createdAt_1")
	requireTTL(t, requireIndex(t, pets, "expiresAt_1"), 0)
	runtimes := requireCollection(t, ForCaller("pets").Collections, "pet_runtimes")
	runtimeToken := requireIndex(t, runtimes, "tokenHash_1")
	if !runtimeToken.Unique || !reflect.DeepEqual(runtimeToken.PartialFilterExpression, bson.D{{Key: "tokenHash", Value: bson.D{{Key: "$type", Value: "string"}}}}) {
		t.Fatalf("pet_runtimes tokenHash_1 = %#v", runtimeToken)
	}
	requireIndex(t, runtimes, "lease.expiresAt_1")
	if !requireIndex(t, requireCollection(t, ForCaller("pets").Collections, "pet_settings"), "userId_1").Unique {
		t.Fatal("pet_settings userId unique missing")
	}
	requireTTL(t, requireIndex(t, requireCollection(t, ForCaller("pets").Collections, "pet_readiness"), "expiresAt_1"), 0)

	goals := requireCollection(t, ForCaller("goals-completion").Collections, "goal_contributions")
	requireKeys(t, requireIndex(t, goals, "channel_1_goal_1_occurredAt_1"), bson.D{key("channel", 1), key("goal", 1), key("occurredAt", 1)})
	requireTTL(t, requireIndex(t, goals, "expiresAt_1"), 0)

	domainForEvents := requireCollection(t, ForCaller("raid-analytics").Collections, "domain_events")
	if !requireIndex(t, domainForEvents, "eventKey_1").Unique {
		t.Fatal("domain_events eventKey unique missing")
	}
	if !requireIndex(t, domainForEvents, "source_1_sourceEventId_1_type_1").Unique {
		t.Fatal("domain_events source/sourceEventId/type unique missing")
	}
	viewer := requireIndex(t, domainForEvents, "payload.event.user_id_1_occurredAt_-1__id_-1")
	requirePartial(t, viewer, bson.D{
		{Key: "topic", Value: "channel"},
		{Key: "payload.event.user_id", Value: bson.D{{Key: "$type", Value: "string"}}},
	})
	requirePartial(t, requireIndex(t, domainForEvents, "dispatchPending_1__id_1"), bson.D{{Key: "dispatchPending", Value: true}})
	requirePartial(t, requireIndex(t, domainForEvents, "topic_1_metadata.durableChatHandled_1__id_1"), bson.D{{Key: "metadata.durableChatHandled", Value: true}})
	requireTTL(t, requireIndex(t, domainForEvents, "expiresAt_1"), 0)
	for _, name := range []string{"type_1", "topic_1", "ownerUserId_1", "channelID_1", "topic_1__id_1", "topic_1_source_1__id_1", "channelID_1_source_1_type_1_occurredAt_1__id_1", "topic_1_occurredAt_-1__id_-1", "payload.event.chatter_user_id_1_occurredAt_-1__id_-1", "payload.event.from_broadcaster_user_id_1_occurredAt_-1__id_-1", "payload.event.requester_user_id_1_occurredAt_-1__id_-1"} {
		requireIndex(t, domainForEvents, name)
	}
}

func TestTTLAndPartialContracts(t *testing.T) {
	t.Parallel()
	activity := requireCollection(t, ForCaller("ASTActivity").Collections, "activity_logs")
	requireTTL(t, requireIndex(t, activity, "expiresAt_1"), 0)
	requirePartial(t, requireIndex(t, activity, "problems_at"), bson.D{{Key: "outcome", Value: bson.D{{Key: "$in", Value: bson.A{"skipped", "blocked", "failed"}}}}})
	requireKeys(t, requireIndex(t, activity, "problems_at"), bson.D{key("at", -1), key("_id", -1)})
	requirePartial(t, requireIndex(t, activity, "actorID_1_at_-1__id_-1"), bson.D{{Key: "actorID", Value: bson.D{{Key: "$gt", Value: ""}}}})
	requirePartial(t, requireIndex(t, activity, "actorLogin_1_at_-1__id_-1"), bson.D{{Key: "actorLogin", Value: bson.D{{Key: "$gt", Value: ""}}}})

	streamActivity := requireCollection(t, ForCaller("stream-activity").Collections, "stream_activities")
	requireTTL(t, requireIndex(t, streamActivity, "expiresAt_1"), 0)
	aggregates := requireCollection(t, ForCaller("stream-activity").Collections, "stream_activity_aggregates")
	requireTTL(t, requireIndex(t, aggregates, "expiresAt_1"), 0)

	dashboard := ForCaller("dashboard-activity").Collections
	requireTTL(t, requireIndex(t, requireCollection(t, dashboard, "dashboard_activity_dailies"), "expiresAt_1"), 0)
	requireIndex(t, requireCollection(t, dashboard, "dashboard_activity_summaries"), "nextRefreshAt_1_leaseUntil_1")
	insights := requireCollection(t, dashboard, "dashboard_insights")
	requireIndex(t, insights, "nextRefreshAt_1_leaseUntil_1")
	requireTTL(t, requireIndex(t, insights, "expiresAt_1"), 0)

	raids := ForCaller("raid-sessions").Collections
	requireTTL(t, requireIndex(t, requireCollection(t, raids, "raid_sessions"), "purgeAt_1"), 0)
	requireTTL(t, requireIndex(t, requireCollection(t, raids, "raid_followers"), "purgeAt_1"), 0)
	requireTTL(t, requireIndex(t, requireCollection(t, raids, "raid_moderation_requests"), "purgeAt_1"), 0)
	requireIndex(t, requireCollection(t, raids, "follow_defense_settings"), "channelID_1")
	requireTTL(t, requireIndex(t, requireCollection(t, raids, "follow_defense_actions"), "purgeAt_1"), 0)

	eventsubRecon := ForCaller("EventsubReconciliationWorker").Collections
	requireIndex(t, requireCollection(t, eventsubRecon, "raid_subscription_preferences"), "channelID_1_direction_1")
	requireIndex(t, requireCollection(t, eventsubRecon, "eventsubs"), "channelID_1_type_1")

	defense := ForCaller("follow-defense").Collections
	requireIndex(t, requireCollection(t, defense, "follow_defense_settings"), "channelID_1")
	requireIndex(t, requireCollection(t, defense, "follow_defense_actions"), "channelID_1_status_1_nextAttemptAt_1_createdAt_1")
	requireIndex(t, requireCollection(t, defense, "follow_defense_actions"), "status_1_expiresAt_1")
	requireIndex(t, requireCollection(t, defense, "follow_defense_actions"), "auditPending_1")
	requireIndex(t, requireCollection(t, defense, "follow_defense_actions"), "raidSessionID_1_followerID_1_status_1")
	requireIndex(t, requireCollection(t, defense, "follow_defense_controls"), "nextAllowedAt_1_lastServedAt_1")
	attacks := requireCollection(t, defense, "follow_attack_logs")
	for _, name := range []string{"targetChannelID_1", "modeTriggered_1", "isRaid_1", "isHateRaid_1", "targetChannelID_1_createdAt_-1", "raidInfo.raiderChannelID_1_isHateRaid_1"} {
		requireIndex(t, attacks, name)
	}

	moderation := ForCaller("SemanticModerationWorker").Collections
	decisions := requireCollection(t, moderation, "moderation_decisions")
	requireTTL(t, requireIndex(t, decisions, "expiresAt_1"), 0)
	for _, name := range []string{"channelID_1_createdAt_-1", "state_1_deadline_1_createdAt_1", "charge.status_1_createdAt_1", "createdAt_-1__id_-1", "userID_1_createdAt_-1__id_-1"} {
		requireIndex(t, decisions, name)
	}
	requireTTL(t, requireIndex(t, requireCollection(t, moderation, "moderation_variation_caches"), "expiresAt_1"), 0)
	jobs := requireCollection(t, moderation, "moderation_variation_jobs")
	requireIndex(t, jobs, "state_1_createdAt_1")
	requireTTL(t, requireIndex(t, jobs, "expiresAt_1"), 0)
	actionLogs := requireCollection(t, moderation, "moderation_action_logs")
	requireIndex(t, actionLogs, "channelID_1")
	requireTTL(t, requireIndex(t, actionLogs, "createdAt_1"), 30*86400)
	requireIndex(t, requireCollection(t, moderation, "channel_moderation_settings"), "channelID_1")

	dispositions := requireCollection(t, ForCaller("interaction_dispositions").Collections, "interaction_dispositions")
	requireTTL(t, requireIndex(t, dispositions, "at_1"), 100*86400)
	requireIndex(t, dispositions, "channelID_1")

	receipts := requireCollection(t, ForCaller("stream-analytics").Collections, "stream_operations_receipts")
	requireTTL(t, requireIndex(t, receipts, "expiresAt_1"), 0)
	requireIndex(t, requireCollection(t, ForCaller("stream-analytics").Collections, "stream_operations_reconciliations"), "pending_1_nextAttemptAt_1_leaseUntil_1")
	requireIndex(t, requireCollection(t, ForCaller("stream-analytics").Collections, "streamviewersnapshots"), "channelID_1_captured_at_-1")
	requireIndex(t, requireCollection(t, ForCaller("stream-analytics").Collections, "cliprecommendationconfigs"), "channelID_1")

	usage := ForCaller("AiUsageBackfillWorker").Collections
	usageReceipts := requireCollection(t, usage, "ai_usage_receipts")
	if !requireIndex(t, usageReceipts, "channelID_1_customerId_1_entryId_1").Unique {
		t.Fatal("ai_usage_receipts unique missing")
	}
	requireTTL(t, requireIndex(t, usageReceipts, "expiresAt_1"), 0)
	requirePartial(t, requireIndex(t, usageReceipts, "actorId_1_occurredAt_-1_entryId_-1"), bson.D{{Key: "actorId", Value: bson.D{{Key: "$type", Value: "string"}}}})
	if !requireIndex(t, requireCollection(t, usage, "ai_usage_dailies"), "channelID_1_customerId_1_date_1").Unique {
		t.Fatal("ai_usage_dailies unique missing")
	}
	requireTTL(t, requireIndex(t, requireCollection(t, usage, "ai_usage_dailies"), "expiresAt_1"), 0)
	if !requireIndex(t, requireCollection(t, usage, "ai_usage_ledger_states"), "channelID_1_customerId_1").Unique {
		t.Fatal("ai_usage_ledger_states unique missing")
	}
	dashboards := requireCollection(t, usage, "ai_usage_dashboards")
	if !requireIndex(t, dashboards, "key_1").Unique {
		t.Fatal("ai_usage_dashboards key unique missing")
	}
	requireTTL(t, requireIndex(t, dashboards, "expiresAt_1"), 0)

	oauth := requireCollection(t, ForCaller("pets").Collections, "oauth_sessions")
	requireIndex(t, oauth, "grant_id_1")
	requireIndex(t, oauth, "user_id_1")
	requireTTL(t, requireIndex(t, oauth, "expires_at_1"), 0)

	media := requireCollection(t, ForCaller("MediaOptimizeWorker").Collections, "mediaassets")
	if !requireIndex(t, media, "s3Key_1").Unique {
		t.Fatal("mediaassets s3Key unique missing")
	}
	if !requireIndex(t, media, "deletion.requestedAt_1").Sparse {
		t.Fatal("mediaassets deletion.requestedAt sparse missing")
	}
	requireIndex(t, media, "optimize.status_1_optimize.nextAttemptAt_1_createdAt_-1")
	library := requireCollection(t, ForCaller("AST parser").Collections, "usermedialibraryitems")
	requirePartial(t, requireIndex(t, library, "channelID_1_assetID_1_isActive_1"), bson.D{{Key: "isActive", Value: true}})
	if !requireIndex(t, library, "channelID_1_assetID_1_isActive_1").Unique {
		t.Fatal("usermedialibraryitems unique partial missing")
	}
	requireIndex(t, requireCollection(t, ForCaller("PolarBillingEvents").Collections, "referralcodes"), "code_1")
}

func TestAllCollectionsHaveExactStableNames(t *testing.T) {
	t.Parallel()
	collections := AllCollections()
	if len(collections) == 0 {
		t.Fatal("empty index catalog")
	}
	seenCollections := map[string]bool{}
	for _, coll := range collections {
		if coll.Name == "" || seenCollections[coll.Name] {
			t.Fatalf("duplicate or empty collection %q", coll.Name)
		}
		seenCollections[coll.Name] = true
		if len(coll.Indexes) == 0 {
			t.Fatalf("collection %q has no indexes", coll.Name)
		}
		seenIndexes := map[string]bool{}
		for _, index := range coll.Indexes {
			if index.Name == "" || seenIndexes[index.Name] {
				t.Fatalf("collection %q has duplicate or empty index name %q", coll.Name, index.Name)
			}
			seenIndexes[index.Name] = true
			if len(index.Keys) == 0 {
				t.Fatalf("collection %q index %q has empty keys", coll.Name, index.Name)
			}
			if index.Name != "problems_at" && index.Name != defaultIndexName(index.Keys) {
				t.Fatalf("collection %q index %q name != default %q", coll.Name, index.Name, defaultIndexName(index.Keys))
			}
			if len(index.PartialFilterExpression) > 0 && index.Unique && index.Sparse {
				// MongoDB rejects combining sparse with partialFilterExpression.
				t.Fatalf("collection %q index %q combines sparse and partial", coll.Name, index.Name)
			}
			model := index.Model()
			if !reflect.DeepEqual(model.Keys, index.Keys) {
				t.Fatalf("collection %q index %q model keys changed", coll.Name, index.Name)
			}
			resolved := &options.IndexOptions{}
			for _, apply := range model.Options.List() {
				if err := apply(resolved); err != nil {
					t.Fatalf("collection %q index %q options: %v", coll.Name, index.Name, err)
				}
			}
			if resolved.Name == nil || *resolved.Name != index.Name {
				t.Fatalf("collection %q index %q model name = %v", coll.Name, index.Name, resolved.Name)
			}
			if (resolved.Unique != nil && *resolved.Unique) != index.Unique {
				t.Fatalf("collection %q index %q model unique mismatch", coll.Name, index.Name)
			}
			if (resolved.Sparse != nil && *resolved.Sparse) != index.Sparse {
				t.Fatalf("collection %q index %q model sparse mismatch", coll.Name, index.Name)
			}
			if index.ExpireAfterSeconds == nil {
				if resolved.ExpireAfterSeconds != nil {
					t.Fatalf("collection %q index %q unexpected model TTL %v", coll.Name, index.Name, *resolved.ExpireAfterSeconds)
				}
			} else if resolved.ExpireAfterSeconds == nil || *resolved.ExpireAfterSeconds != *index.ExpireAfterSeconds {
				t.Fatalf("collection %q index %q model TTL mismatch", coll.Name, index.Name)
			}
			if len(index.PartialFilterExpression) > 0 && !reflect.DeepEqual(resolved.PartialFilterExpression, index.PartialFilterExpression) {
				t.Fatalf("collection %q index %q model partial mismatch: %#v", coll.Name, index.Name, resolved.PartialFilterExpression)
			}
		}
	}
}
