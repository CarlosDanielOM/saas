package collections_test

import (
	"testing"

	"dimacron/internal/collections"
)

func TestCollectionNamesMatchMongooseContracts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "DomainEvents", got: collections.DomainEvents, want: "domain_events"},
		{name: "DomainEventDeliveries", got: collections.DomainEventDeliveries, want: "domain_event_deliveries"},
		{name: "DomainEventCheckpoints", got: collections.DomainEventCheckpoints, want: "domain_event_checkpoints"},
		{name: "ActivityLogs", got: collections.ActivityLogs, want: "activity_logs"},
		{name: "RaidAnalyticsHistories", got: collections.RaidAnalyticsHistories, want: "raid_analytics_histories"},
		{name: "RaidAnalyticsSummaries", got: collections.RaidAnalyticsSummaries, want: "raid_analytics_summaries"},
		{name: "RaidSessions", got: collections.RaidSessions, want: "raid_sessions"},
		{name: "RaidFollowers", got: collections.RaidFollowers, want: "raid_followers"},
		{name: "RaidModerationRequests", got: collections.RaidModerationRequests, want: "raid_moderation_requests"},
		{name: "FollowDefenseActions", got: collections.FollowDefenseActions, want: "follow_defense_actions"},
		{name: "FollowDefenseControls", got: collections.FollowDefenseControls, want: "follow_defense_controls"},
		{name: "ModerationChatters", got: collections.ModerationChatters, want: "moderation_chatters"},
		{name: "ModerationDecisions", got: collections.ModerationDecisions, want: "moderation_decisions"},
		{name: "ModerationVariationCaches", got: collections.ModerationVariationCaches, want: "moderation_variation_caches"},
		{name: "ModerationVariationJobs", got: collections.ModerationVariationJobs, want: "moderation_variation_jobs"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if test.got != test.want {
				t.Fatalf("%s = %q, want %q", test.name, test.got, test.want)
			}
		})
	}
}
