package indexes

import (
	"slices"
	"strings"
	"testing"
)

func TestWorkerScopes(t *testing.T) {
	for _, tc := range []struct {
		flags, caller string
		want          []*Schema
	}{
		{"--worker=media-optimize", "MediaOptimizeWorker", nil},
		{"--worker=chat-log-retention", "ChatLogRetentionWorker", nil},
		{"--worker=domain-events", "DomainEventsWorker:dispatcher", nil},
		{"--worker=domain-events --consumer=polar-credits-v1", "", nil},
		{"--worker=domain-events --consumer=stream-timeline-v1", "", []*Schema{sessions, markers, activities}},
		{"--worker=domain-events --consumer=stream-analytics-v1", "", []*Schema{sessions, subscriptions}},
		{"--worker=domain-events --consumer=polar-plan-v1", "", []*Schema{receipts, dailies, ledgerStates, dashboards}},
		{"--worker=domain-events --consumer=follow-defense-v1", "", []*Schema{raidSessions, raidFollowers, raidRequests, actions, controls}},
		{"--worker=domain-events", "DomainEventsWorker:raid-history-v1", []*Schema{raidSummary, raidHistory}},
		{"--once", "DomainEventsWorker:stream-timeline-v1", []*Schema{sessions, markers, activities}},
		{"--worker=raid-analytics --once", "", []*Schema{raidSummary, raidHistory}},
		{"--once", "raid-analytics", []*Schema{raidSummary, raidHistory}},
		{"--worker=stream-activity", "", []*Schema{activities, aggregates}},
		{"--worker=dashboard-activity", "", []*Schema{activities, dashboardDaily, dashboardSummary, insights, sessions, snapshots}},
		{"--worker=stream-analytics", "", []*Schema{sessions, snapshots}},
		{"--worker=follow-defense", "", []*Schema{hateSources, attackLogs, actions, controls, raidSessions, raidFollowers, raidRequests, variables}},
		{"--worker=follow-ledger", "", []*Schema{follows}},
		{"--worker=semantic-moderation", "", []*Schema{decisions, variationCaches, variationJobs}},
		{"--worker=temporary-roles", "", []*Schema{moderators}},
		{"--worker=ai-usage-backfill", "", []*Schema{receipts, dailies, ledgerStates, dashboards}},
		{"--once", "AiUsageReceiptsWorker", []*Schema{receipts, dailies, ledgerStates, dashboards}},
		{"--worker=timer", "", []*Schema{commands, rewards, variables}},
		{"--worker=roulette-actions", "", []*Schema{roulette, variables}},
		{"--worker=roulette-completion", "", []*Schema{roulette}},
	} {
		got := ForWorker(strings.Fields(tc.flags), tc.caller)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s %s got %v, want %v", tc.flags, tc.caller, names(got), names(tc.want))
		}
	}
	if !slices.Equal(ForCaller("AST variables"), []*Schema{variables}) || len(ForCaller("unknown")) != 0 {
		t.Error("shared AST hint must follow actual feature use")
	}
}

func names(schemas []*Schema) []string {
	var out []string
	for _, schema := range schemas {
		out = append(out, schema.name)
	}
	return out
}
