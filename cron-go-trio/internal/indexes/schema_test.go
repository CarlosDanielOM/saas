package indexes

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Read back the driver's actual keys and options. Expectations below are
// literals from bb6f4075, independent of the schema builders.
func signature(t *testing.T, model mongo.IndexModel) string {
	t.Helper()
	var parts []string
	for _, key := range model.Keys.(bson.D) {
		switch key.Value {
		case 1:
			parts = append(parts, key.Key)
		case -1:
			parts = append(parts, "-"+key.Key)
		default:
			t.Fatalf("unexpected key direction %v", key)
		}
	}
	var opts options.IndexOptions
	if model.Options != nil {
		for _, set := range model.Options.List() {
			if err := set(&opts); err != nil {
				t.Fatal(err)
			}
		}
	}
	if opts.Unique != nil && *opts.Unique {
		parts = append(parts, "unique")
	}
	if opts.Sparse != nil && *opts.Sparse {
		parts = append(parts, "sparse")
	}
	if opts.ExpireAfterSeconds != nil {
		parts = append(parts, fmt.Sprintf("ttl=%d", *opts.ExpireAfterSeconds))
	}
	if opts.Name != nil {
		parts = append(parts, "name="+*opts.Name)
	}
	if opts.PartialFilterExpression != nil {
		raw, err := json.Marshal(opts.PartialFilterExpression)
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, " ")
}

func TestMongooseIndexes(t *testing.T) {
	for _, tc := range []struct {
		schema *Schema
		name   string
		want   string
	}{
		{raidSummary, "raid_analytics_summaries", "nextRefreshAt leaseUntil"},
		{variables, "astvariables", "channelID, channelID scopeType scopeName userId unique, channelID scopeType scopeName userLogin unique"},
		{hateSources, "follow_hate_raid_sources", "targetChannelID, raiderChannelID, targetChannelID raiderChannelID unique, targetChannelID -count"},
		{sessions, "streamsessions", "channelID, stream_id, started_at, ended_at, status, channelID -started_at, channelID -started_at ended_at, channelID stream_id unique, channelID ended_at unique {\"ended_at\":null}"},
		{snapshots, "streamviewersnapshots", "channelID, session_id, stream_id, captured_at, channelID -captured_at, session_id captured_at"},
		{markers, "stream_markers", "channelID session_id key unique, channelID session_id occurredAt _id, channelID session_id kind occurredAt _id, expiresAt ttl=0"},
		{subscriptions, "stream_subscription_ledgers", "platform, streamer_id, user_id, sub_tier_normalized, status, last_event_at, streamer_id status, platform streamer_id user_id -last_event_at, event_key unique sparse, platform streamer_id user_id status unique {\"status\":\"active\"}"},
		{follows, "follow_relationship_ledgers", "platform, follower_id, followed_id, mutual, status, last_event_at, followed_id status, followed_id mutual status, follower_id status, platform follower_id followed_id status unique {\"status\":\"active\"}"},
		{moderators, "temporary_moderators", "channelID, userID, expireTimestamp, channelID userID unique"},
		{activities, "stream_activities", "processed occurredAt _id, channelID session_id processed expiresAt, channelID session_id kind occurredAt _id, expiresAt ttl=0, dashboardProcessed kind occurredAt _id, channelID dashboardProcessed kind occurredAt"},
		{aggregates, "stream_activity_aggregates", "channelID session_id scope kind key -count _id, channelID session_id scope kind -count _id, channelID session_id scope bucket, expiresAt ttl=0"},
		{dashboardDaily, "dashboard_activity_dailies", "channelID day kind, expiresAt ttl=0"},
		{dashboardSummary, "dashboard_activity_summaries", "nextRefreshAt leaseUntil"},
		{insights, "dashboard_insights", "nextRefreshAt leaseUntil, expiresAt ttl=0"},
		{raidHistory, "raid_analytics_histories", "channelID -occurredAt _id, channelID direction peerID -occurredAt, channelID direction followsComputedAt occurredAt, channelID direction occurredAt _id, expiresAt ttl=0"},
		{raidSessions, "raid_sessions", "channelID -startedAt, purgeAt ttl=0"},
		{raidFollowers, "raid_followers", "sessionID followedAt _id, channelID followedAt, sessionID userID, purgeAt ttl=0"},
		{raidRequests, "raid_moderation_requests", "status nextAttemptAt, purgeAt ttl=0"},
		{actions, "follow_defense_actions", "channelID status nextAttemptAt createdAt, status expiresAt, auditPending, raidSessionID followerID status, purgeAt ttl=0"},
		{controls, "follow_defense_controls", "nextAllowedAt lastServedAt"},
		{attackLogs, "follow_attack_logs", "targetChannelID, modeTriggered, isRaid, isHateRaid, targetChannelID -createdAt, raidInfo.raiderChannelID isHateRaid"},
		{decisions, "moderation_decisions", "expiresAt ttl=0, channelID -createdAt, state deadline createdAt, charge.status createdAt, -createdAt -_id, userID -createdAt -_id"},
		{variationCaches, "moderation_variation_caches", "expiresAt ttl=0"},
		{variationJobs, "moderation_variation_jobs", "state createdAt, expiresAt ttl=0"},
		{receipts, "ai_usage_receipts", "channelID customerId entryId unique, channelID customerId -occurredAt -entryId, " +
			"channelID customerId category -occurredAt -entryId, channelID customerId source -occurredAt -entryId, " +
			"channelID customerId resourceId -occurredAt -entryId, channelID customerId requestId -occurredAt -entryId, " +
			"channelID customerId entryKind -occurredAt -entryId, channelID customerId adjustmentType -occurredAt -entryId, " +
			"expiresAt ttl=0, -occurredAt -entryId, category -occurredAt -entryId, actorId -occurredAt -entryId {\"actorId\":{\"$type\":\"string\"}}, " +
			"channelID customerId aggDay aggPending name=channelID_1_customerId_1_aggDay_1_aggPending_1_partial {\"aggPending\":{\"$type\":\"string\"}}, " +
			"channelID customerId occurredAt expiresAt category entryKind credits name=channelID_1_customerId_1_occurredAt_1_expiresAt_1_rollup"},
		{dailies, "ai_usage_dailies", "channelID customerId date unique, expiresAt ttl=0"},
		{ledgerStates, "ai_usage_ledger_states", "channelID customerId unique"},
		{dashboards, "ai_usage_dashboards", "key unique, channelID customerId, dirty refreshedAt, expiresAt ttl=0"},
		{pendingSpeech, "tts_usage_pending", "entryId unique, nextAttemptAt"},
		{gifts, "creditgifts", "nextAttemptAt leaseUntil, checkoutId"},
		{duels, "duel_widgets", "dueAt"},
		{restores, "duel_moderator_restores", "dueAt"},
		{results, "duel_results", "channel winner loser"},
		{widgets, "widget_channels", "dueAt"},
		{roulette, "roulette_channels", "dueAt, actionDueAt"},
		{commands, "commands", "availability.nextAt sparse"},
		{rewards, "redemptionrewards", "availability.nextAt sparse"},
		{activityLog, "activity_logs", "expiresAt ttl=0, -at -_id, channelID -at -_id, kind -at -_id, " +
			"-at -_id name=problems_at {\"outcome\":{\"$in\":[\"skipped\",\"blocked\",\"failed\"]}}, " +
			"actorID -at -_id {\"actorID\":{\"$gt\":\"\"}}, actorLogin -at -_id {\"actorLogin\":{\"$gt\":\"\"}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, model := range tc.schema.models {
				got = append(got, signature(t, model))
			}
			if tc.schema.name != tc.name || strings.Join(got, ", ") != tc.want {
				t.Fatalf("got %s %v, want %s %s", tc.schema.name, got, tc.name, tc.want)
			}
		})
	}
}
