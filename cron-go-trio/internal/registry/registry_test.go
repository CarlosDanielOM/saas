package registry

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func names() []string {
	var out []string
	for _, w := range All() {
		out = append(out, w.Name)
	}
	return out
}

func TestRegistryHoldsAll32WorkersInTSOrder(t *testing.T) {
	want := []string{
		"dashboard-activity", "raid-analytics", "stream-activity", "goals", "duel", "widgets", "credit-gifts",
		"semantic-moderation", "roulette-actions", "roulette-completion", "follow-defense-baseline", "raid-sessions",
		"follow-defense-actions", "follow-defense", "follow-ledger", "stream-analytics", "domain-events",
		"eventsub-reconciliation", "free-credit-reset", "ai-usage-receipts", "ai-usage-backfill", "tts-usage", "stream-memory",
		"temporary-roles", "timer", "activation-reminder", "vod-clip-recommender", "chat-log-retention", "media-optimize",
		"growth-commercial", "growth-delivery", "billing-emails",
	}
	if got := names(); !slices.Equal(got, want) {
		t.Fatalf("names = %v", got)
	}
}

func TestEnableVariablesMatchTS(t *testing.T) {
	var gated []string
	for _, w := range All() {
		if w.EnabledEnv != "" {
			gated = append(gated, w.EnabledEnv)
		}
	}
	want := []string{
		"EVENTSUB_RECONCILIATION_ENABLED", "FREE_CREDIT_RESET_ENABLED", "AI_USAGE_RECEIPTS_ENABLED", "AI_USAGE_BACKFILL_ENABLED",
		"CHAT_LOG_RETENTION_ENABLED", "MEDIA_OPTIMIZE_ENABLED", "GROWTH_COMMERCIAL_ENABLED", "GROWTH_DELIVERY_ENABLED",
		"BILLING_EMAILS_ENABLED",
	}
	if !slices.Equal(gated, want) {
		t.Fatalf("gated = %v", gated)
	}
}

func TestPrefixesAreTheTSEntryFileNames(t *testing.T) {
	// The TS prefix is basename(distEntry) without ".worker.js": dashes become
	// underscores except in the two entries whose files keep dashes.
	dashed := map[string]bool{"roulette-actions": true, "activation-reminder": true}
	valid := regexp.MustCompile(`^[a-z][a-z_-]*[a-z]$`)
	seen := map[string]bool{}
	for _, w := range All() {
		want := w.Name
		if !dashed[w.Name] {
			want = strings.ReplaceAll(w.Name, "-", "_")
		}
		if w.Prefix != want || !valid.MatchString(w.Prefix) {
			t.Errorf("%s prefix = %q, want %q", w.Name, w.Prefix, want)
		}
		if seen[w.Prefix] {
			t.Errorf("duplicate prefix %q", w.Prefix)
		}
		seen[w.Prefix] = true
		if w.Run == nil {
			t.Errorf("%s has no Run", w.Name)
		}
	}
	if w, _ := Lookup("roulette-completion"); w.Prefix != "roulette_completion" {
		t.Fatalf("roulette-completion prefix = %q", w.Prefix)
	}
}

func TestLookupIsExactAndAllIsACopy(t *testing.T) {
	for _, name := range names() {
		if w, ok := Lookup(name); !ok || w.Name != name {
			t.Fatalf("Lookup(%q) = %v, %v", name, w.Name, ok)
		}
	}
	for _, name := range []string{"", "Timer", "timer ", "follow_ledger", "dashboard"} {
		if _, ok := Lookup(name); ok {
			t.Fatalf("Lookup(%q) matched", name)
		}
	}
	first := All()
	first[0].Name = "changed"
	if All()[0].Name != "dashboard-activity" {
		t.Fatal("All exposes the registry backing array")
	}
}
