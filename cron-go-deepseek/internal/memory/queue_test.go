package memory

import (
	"strings"
	"testing"
	"time"
)

func TestPeriodTokensAndDedupeKeys(t *testing.T) {
	// 2024-01-01 is Monday of ISO week 1.
	week := time.Date(2024, 1, 1, 0, 15, 0, 0, time.UTC)
	if got := GetWeeklyMaintenancePeriodToken(week); got != "2024-W01" {
		t.Fatalf("weekly token = %q", got)
	}
	// 2021-01-01 is Friday, belongs to 2020-W53.
	isoEdge := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := GetWeeklyMaintenancePeriodToken(isoEdge); got != "2020-W53" {
		t.Fatalf("ISO edge token = %q", got)
	}
	monthly := time.Date(2026, 3, 9, 12, 0, 0, 0, time.UTC)
	if got := GetMonthlyMaintenancePeriodToken(monthly); got != "2026-03" {
		t.Fatalf("monthly token = %q", got)
	}
	if got := GetStreamMemorySummaryDedupeKey(" ch-ñ ", " ses-🎬 ", " stream "); got != "cron:jobs:dedupe:stream-memory-summary:ch-ñ:ses-🎬:stream" {
		t.Fatalf("summary dedupe key = %q", got)
	}
	if got := GetMaintenanceDedupeKey(" ch-ñ ", "weekly", " 2026-W01 "); got != "cron:jobs:dedupe:stream-memory-weekly:ch-ñ:2026-W01" {
		t.Fatalf("maintenance dedupe key = %q", got)
	}
	if strings.Contains(GetCronJobDedupeKey("x"), " ") {
		t.Fatal("unexpected whitespace")
	}
}
