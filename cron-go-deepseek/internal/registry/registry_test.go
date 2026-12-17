package registry

import "testing"

func TestAllOrderNamesPrefixesAndEnabledEnv(t *testing.T) {
	type expectedWorker struct {
		name       string
		prefix     string
		enabledEnv string
	}
	expected := []expectedWorker{
		{"dashboard-activity", "dashboard_activity", ""},
		{"raid-analytics", "raid_analytics", ""},
		{"stream-activity", "stream_activity", ""},
		{"goals", "goals", ""},
		{"duel", "duel", ""},
		{"widgets", "widgets", ""},
		{"credit-gifts", "credit_gifts", ""},
		{"semantic-moderation", "semantic_moderation", ""},
		{"roulette-actions", "roulette-actions", ""},
		{"roulette-completion", "roulette_completion", ""},
		{"follow-defense-baseline", "follow_defense_baseline", ""},
		{"raid-sessions", "raid_sessions", ""},
		{"follow-defense-actions", "follow_defense_actions", ""},
		{"follow-defense", "follow_defense", ""},
		{"follow-ledger", "follow_ledger", ""},
		{"stream-analytics", "stream_analytics", ""},
		{"domain-events", "domain_events", ""},
		{"eventsub-reconciliation", "eventsub_reconciliation", "EVENTSUB_RECONCILIATION_ENABLED"},
		{"free-credit-reset", "free_credit_reset", "FREE_CREDIT_RESET_ENABLED"},
		{"ai-usage-receipts", "ai_usage_receipts", "AI_USAGE_RECEIPTS_ENABLED"},
		{"ai-usage-backfill", "ai_usage_backfill", "AI_USAGE_BACKFILL_ENABLED"},
		{"tts-usage", "tts_usage", ""},
		{"stream-memory", "stream_memory", ""},
		{"temporary-roles", "temporary_roles", ""},
		{"timer", "timer", ""},
		{"activation-reminder", "activation-reminder", ""},
		{"vod-clip-recommender", "vod_clip_recommender", ""},
		{"chat-log-retention", "chat_log_retention", "CHAT_LOG_RETENTION_ENABLED"},
		{"media-optimize", "media_optimize", "MEDIA_OPTIMIZE_ENABLED"},
		{"growth-commercial", "growth_commercial", "GROWTH_COMMERCIAL_ENABLED"},
		{"growth-delivery", "growth_delivery", "GROWTH_DELIVERY_ENABLED"},
	}
	if len(All) != len(expected) {
		t.Fatalf("len(All) = %d, want %d", len(All), len(expected))
	}
	for i, want := range expected {
		got := All[i]
		if got.Name != want.name {
			t.Errorf("All[%d].Name = %q, want %q", i, got.Name, want.name)
		}
		if got.Prefix != want.prefix {
			t.Errorf("All[%d].Prefix = %q, want %q", i, got.Prefix, want.prefix)
		}
		if got.EnabledEnv != want.enabledEnv {
			t.Errorf("All[%d].EnabledEnv = %q, want %q", i, got.EnabledEnv, want.enabledEnv)
		}
		if got.Run == nil {
			t.Errorf("All[%d].Run is nil for %q", i, got.Name)
		}
	}
}

func TestLookupAndWorkerNamesWithoutHyphens(t *testing.T) {
	for _, worker := range All {
		got, ok := Lookup(worker.Name)
		if !ok {
			t.Fatalf("Lookup(%q) not found", worker.Name)
		}
		if got.Name != worker.Name || got.Prefix != worker.Prefix || got.EnabledEnv != worker.EnabledEnv {
			t.Errorf("Lookup(%q) = %+v, want %+v", worker.Name, got, worker)
		}
	}
	if _, ok := Lookup("missing-worker"); ok {
		t.Fatal("Lookup(missing-worker) unexpectedly found")
	}
	if _, ok := Lookup("Timer"); ok {
		t.Fatal("Lookup(Timer) unexpectedly found")
	}
}
