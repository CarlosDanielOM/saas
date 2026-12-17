package queue

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

func TestProducerDedupeKeysAndPeriods(t *testing.T) {
	if got := StreamMemorySummaryDedupeKey(" canal ", "", "42"); got != "cron:jobs:dedupe:stream-memory-summary:canal:42" {
		t.Fatalf("summary key = %q", got)
	}
	if got := MaintenanceDedupeKey("canal", Weekly, "2026-W01"); got != "cron:jobs:dedupe:stream-memory-weekly:canal:2026-W01" {
		t.Fatalf("maintenance key = %q", got)
	}
	if got := ClipRecommendationDedupeKey("c", "s", ""); got != "cron:jobs:dedupe:clip-recommendation-analysis:c:s" {
		t.Fatalf("clip key = %q", got)
	}
	if got := FollowLedgerDedupeKey(" 漢 "); got != "cron:jobs:dedupe:follow-ledger-sync:漢" {
		t.Fatalf("follow key = %q", got)
	}
	weeks := map[time.Time]string{
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC):   "2026-W01",
		time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC):   "2026-W53",
		time.Date(2024, 12, 30, 0, 0, 0, 0, time.UTC): "2025-W01",
		time.Date(2026, 11, 2, 0, 15, 0, 0, time.UTC): "2026-W45",
		// 23:30 at UTC-5 on Sunday is Monday in UTC.
		time.Date(2026, 11, 1, 23, 30, 0, 0, time.FixedZone("x", -5*3600)): "2026-W45",
	}
	for at, want := range weeks {
		if got := WeeklyPeriodToken(at); got != want {
			t.Errorf("WeeklyPeriodToken(%v) = %s, want %s", at, got, want)
		}
	}
	if got := MonthlyPeriodToken(time.Date(2026, 12, 31, 23, 0, 0, 0, time.FixedZone("x", -3600))); got != "2027-01" {
		t.Fatalf("monthly = %s", got)
	}
}

func TestStreamMemorySummaryWireAndDurableAcceptance(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	input := SummaryInput{ChannelID: " 533538623 ", SessionID: "sesión-🎮", StreamID: "42", NotBeforeUnix: 1793664000, RequestedBy: " api "}
	result, err := h.queue.EnqueueStreamMemorySummary(ctx, input)
	if err != nil || !result.Enqueued || result.Message != MessageDurablyAccepted {
		t.Fatalf("result = %+v %v", result, err)
	}
	want := `{"id":"00000000-0000-4000-8000-000000000001","job":"stream-memory-summary","requestedAt":"2026-11-02T00:00:00.000Z",` +
		`"requestedBy":"api","accountID":"533538623","channelID":"533538623","data":{"reason":"stream_offline","source":"stream_offline",` +
		`"sessionID":"sesión-🎮","streamID":"42","notBeforeUnix":1793664000},"dedupeKey":"cron:jobs:dedupe:stream-memory-summary:533538623:sesión-🎮:42"}`
	if got := Serialize(*result.Job); got != want {
		t.Fatalf("wire\n got %s\nwant %s", got, want)
	}
	if result.DedupeKey != StreamMemorySummaryDedupeKey("533538623", "sesión-🎮", "42") {
		t.Fatal("dedupe key")
	}
	// notBeforeUnix is in the future: accepted but not yet published.
	if len(h.redis.list(StreamMemoryQueueKey)) != 0 {
		t.Fatal("future job published early")
	}
	intent := h.intents.all()[0]
	if !intent.DueAt.Equal(time.Unix(1793664000, 0).UTC()) || !intent.DedupeUntil.Equal(h.clock.Now().Add(12*time.Hour)) {
		t.Fatalf("intent times = %v %v", intent.DueAt, intent.DedupeUntil)
	}
	if intent.AutomaticKey != "cron:jobs:accepted:stream-memory-summary:533538623:sesión-🎮" {
		t.Fatalf("automatic key = %q", intent.AutomaticKey)
	}
	// A corrected stream ID is the same automatic session job.
	input.StreamID = "43"
	again, _ := h.queue.EnqueueStreamMemorySummary(ctx, input)
	if again.Enqueued || again.Message != MessageAlreadyAccepted || again.Job.ID != result.Job.ID {
		t.Fatalf("again = %+v", again)
	}
	if invalid, _ := h.queue.EnqueueStreamMemorySummary(ctx, SummaryInput{ChannelID: " "}); invalid.Message != MessageInvalidChannel || invalid.Job != nil {
		t.Fatal("invalid channel")
	}
}

func TestLegacyRedisMarkerBecomesLegacyAcceptance(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.redis.strings["cron:jobs:accepted:stream-memory-summary:canal:s"] = "1"
	result, err := h.queue.EnqueueStreamMemorySummary(ctx, SummaryInput{ChannelID: "canal", SessionID: "s"})
	if err != nil || result.Enqueued || result.Message != MessageAlreadyAccepted {
		t.Fatalf("result = %+v %v", result, err)
	}
	if intent := h.intents.all()[0]; intent.Status != StatusLegacyAccepted {
		t.Fatalf("status = %s", intent.Status)
	}
	if len(h.redis.list(StreamMemoryQueueKey)) != 0 {
		t.Fatal("a bare legacy marker must not publish work")
	}
}

func TestMaintenanceProducer(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.vars[envWeeklyDedupe] = "120"
	weekly, err := h.queue.EnqueueMemoryMaintenance(ctx, MaintenanceInput{ChannelID: "canal", Cadence: Weekly})
	if err != nil || !weekly.Enqueued {
		t.Fatalf("weekly = %+v %v", weekly, err)
	}
	want := `"data":{"cadence":"weekly","periodToken":"2026-W45","reason":"weekly_maintenance","source":"weekly_maintenance"},` +
		`"dedupeKey":"cron:jobs:dedupe:stream-memory-weekly:canal:2026-W45"}`
	if got := Serialize(*weekly.Job); !strings.HasSuffix(got, want) {
		t.Fatalf("weekly wire = %s", got)
	}
	if queued := h.redis.list(StreamMemoryQueueKey); len(queued) != 1 {
		t.Fatal("due maintenance publishes at once")
	}
	if !h.intents.all()[0].DedupeUntil.Equal(h.clock.Now().Add(2 * time.Minute)) {
		t.Fatal("weekly dedupe from env")
	}
	monthly, _ := h.queue.EnqueueMemoryMaintenance(ctx, MaintenanceInput{ChannelID: "canal", Cadence: Monthly, PeriodToken: "2026-11", Reason: "monthly_scheduled"})
	if !monthly.Enqueued || monthly.Job.Job != StreamMemoryMonthlyJob || monthly.DedupeKey != MaintenanceDedupeKey("canal", Monthly, "2026-11") {
		t.Fatalf("monthly = %+v", monthly)
	}
	if bad, _ := h.queue.EnqueueMemoryMaintenance(ctx, MaintenanceInput{ChannelID: "canal", Cadence: "daily"}); bad.Message != MessageInvalidCadence {
		t.Fatal("invalid cadence")
	}
}

func TestClipProducerValidatesAndBuildsTokens(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if missing, _ := h.queue.EnqueueClipRecommendation(ctx, ClipInput{ChannelID: "c"}); missing.Message != MessageMissingVOD {
		t.Fatal("missing VOD")
	}
	result, err := h.queue.EnqueueClipRecommendation(ctx, ClipInput{ChannelID: "c", VodURL: " https://v/1 ", Source: "manual", NotBeforeUnix: math.NaN()})
	if err != nil || !result.Enqueued {
		t.Fatalf("clip = %+v %v", result, err)
	}
	if result.DedupeKey != "cron:jobs:dedupe:clip-recommendation-analysis:c:https://v/1" {
		t.Fatalf("token falls back to the VOD URL: %s", result.DedupeKey)
	}
	wantData := `"data":{"channel":"","sessionID":"","streamID":"","vodID":"","vodUrl":"https://v/1","source":"manual","vodDurationMinutes":0,"notBeforeUnix":0}`
	if got := Serialize(*result.Job); !strings.Contains(got, wantData) {
		t.Fatalf("clip wire = %s", got)
	}
	if queued := h.redis.list(ClipQueueKey); len(queued) != 1 || queued[0] != Serialize(*result.Job) {
		t.Fatal("manual clip job is published")
	}
}
