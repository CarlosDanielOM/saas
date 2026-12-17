package ttsusage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/tts"
)

var testNow = time.Date(2026, 11, 16, 17, 0, 0, 0, time.UTC)

type sentCall struct {
	EntryID    string
	Credits    int64
	Characters int64
	CostUSD    float64
}

type logCall struct {
	Level   string
	Message string
	Details map[string]any
}

type fakeDeps struct {
	t            *testing.T
	now          time.Time
	rows         []*tts.PendingUsage
	due          map[string]time.Time
	lookups      map[string]tts.GenerationLookup
	lookupErrors map[string]error
	sendResult   DeliveryResult
	flushResult  DeliveryResult
	events       []string
	sent         []sentCall
	logs         []logCall
	health       HealthCounts
	healthErr    error
}

func newHarness(t *testing.T, rows []*tts.PendingUsage, lookups map[string]tts.GenerationLookup) *fakeDeps {
	t.Helper()
	due := make(map[string]time.Time, len(rows))
	for _, row := range rows {
		due[row.ID] = testNow
	}
	if lookups == nil {
		lookups = map[string]tts.GenerationLookup{}
	}
	return &fakeDeps{
		t:            t,
		now:          testNow,
		rows:         rows,
		due:          due,
		lookups:      lookups,
		lookupErrors: map[string]error{},
		sendResult:   DeliveryResult{Recorded: true},
		flushResult:  DeliveryResult{Recorded: true},
	}
}

func (d *fakeDeps) ClaimDue(_ context.Context, now, leaseUntil time.Time) (*tts.PendingUsage, error) {
	for _, row := range d.rows {
		at, ok := d.due[row.ID]
		if !ok || at.After(now) {
			continue
		}
		if leaseUntil.Sub(now) != tts.ClaimLease {
			d.t.Errorf("lease = %s, want %s", leaseUntil.Sub(now), tts.ClaimLease)
		}
		d.due[row.ID] = leaseUntil
		return row, nil
	}
	return nil, nil
}

func (d *fakeDeps) Reschedule(_ context.Context, id string, at time.Time, lastError *string) error {
	message := ""
	if lastError != nil {
		message = *lastError
	}
	d.due[id] = at
	d.events = append(d.events, strings.TrimSpace(fmt.Sprintf("reschedule %s +%d %s", id, at.Sub(d.now).Milliseconds(), message)))
	return nil
}

func (d *fakeDeps) MarkQueued(_ context.Context, id string, at time.Time, lastError string) error {
	for _, row := range d.rows {
		if row.ID == id {
			row.Queued = true
			break
		}
	}
	d.due[id] = at
	d.events = append(d.events, strings.TrimSpace(fmt.Sprintf("queued %s +%d %s", id, at.Sub(d.now).Milliseconds(), lastError)))
	return nil
}

func (d *fakeDeps) Remove(_ context.Context, id string) error {
	delete(d.due, id)
	d.events = append(d.events, "remove "+id)
	return nil
}

func (d *fakeDeps) LookupGeneration(_ context.Context, generationID string) (tts.GenerationLookup, error) {
	if err, ok := d.lookupErrors[generationID]; ok {
		return tts.GenerationLookup{}, err
	}
	if lookup, ok := d.lookups[generationID]; ok {
		return lookup, nil
	}
	return tts.GenerationLookup{Status: tts.LookupPending}, nil
}

func (d *fakeDeps) Send(_ context.Context, row *tts.PendingUsage, costUSD float64) DeliveryResult {
	d.sent = append(d.sent, sentCall{
		EntryID:    row.EntryID,
		Credits:    row.Credits,
		Characters: row.Characters,
		CostUSD:    costUSD,
	})
	return d.sendResult
}

func (d *fakeDeps) Flush(_ context.Context, row *tts.PendingUsage) DeliveryResult {
	d.events = append(d.events, "flush "+row.ChannelID)
	return d.flushResult
}

func (d *fakeDeps) Log(_ context.Context, level, message string, details map[string]any) {
	copied := make(map[string]any, len(details))
	for key, value := range details {
		copied[key] = value
	}
	d.logs = append(d.logs, logCall{Level: level, Message: message, Details: copied})
}

func (d *fakeDeps) Now() time.Time {
	return d.now
}

func (d *fakeDeps) Health(_ context.Context) (HealthCounts, error) {
	return d.health, d.healthErr
}

func pendingRow(id string, age time.Duration, generationID string) *tts.PendingUsage {
	if generationID == "" {
		generationID = "gen-" + id
	}
	return &tts.PendingUsage{
		ID:           id,
		EntryID:      "entry-" + id,
		ChannelID:    "42",
		CustomerID:   "customer",
		Provider:     "fish",
		Backend:      "fish-audio/drama-3",
		GenerationID: generationID,
		Bytes:        41,
		Characters:   32,
		Credits:      48,
		Usage:        map[string]any{"source": "chat"},
		OccurredAt:   testNow.Add(-age),
		Attempts:     1,
		Queued:       false,
	}
}

func TestPassSendsLineWithRealChargeAndRemoves(t *testing.T) {
	deps := newHarness(t,
		[]*tts.PendingUsage{pendingRow("a", 40*time.Second, "")},
		map[string]tts.GenerationLookup{"gen-a": {Status: tts.LookupFound, CostUSD: 0.00008}},
	)
	svc := NewService(deps, 25)
	result, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if result != (PassResult{Events: 1, Failed: false, More: false}) {
		t.Fatalf("result = %+v", result)
	}
	wantSent := []sentCall{{EntryID: "entry-a", Credits: 48, Characters: 32, CostUSD: 0.00008}}
	if !reflect.DeepEqual(deps.sent, wantSent) {
		t.Fatalf("sent = %+v, want %+v", deps.sent, wantSent)
	}
	if !reflect.DeepEqual(deps.events, []string{"remove a"}) {
		t.Fatalf("events = %v", deps.events)
	}
	if len(deps.logs) != 1 || deps.logs[0].Level != "info" || deps.logs[0].Message != "Voice usage sent with provider cost" {
		t.Fatalf("logs = %+v", deps.logs)
	}
	if deps.logs[0].Details["count"] != 1 || deps.logs[0].Details["fromProvider"] != 1 {
		t.Fatalf("info details = %+v", deps.logs[0].Details)
	}
}

func TestPassWaitsForLookupThenFallsBackToListPrice(t *testing.T) {
	t.Run("not recorded yet waits and retries", func(t *testing.T) {
		deps := newHarness(t, []*tts.PendingUsage{pendingRow("b", 40*time.Second, "")}, nil)
		result, err := NewService(deps, 25).Pass(context.Background())
		if err != nil {
			t.Fatalf("Pass error: %v", err)
		}
		if result != (PassResult{Events: 1, Failed: false, More: false}) {
			t.Fatalf("result = %+v", result)
		}
		if len(deps.sent) != 0 {
			t.Fatalf("sent = %+v, want none", deps.sent)
		}
		wantEvents := []string{fmt.Sprintf("reschedule b +%d", tts.LookupRetry.Milliseconds())}
		if !reflect.DeepEqual(deps.events, wantEvents) {
			t.Fatalf("events = %v, want %v", deps.events, wantEvents)
		}
	})

	t.Run("failed provider lookup stores the error and marks the pass failed", func(t *testing.T) {
		deps := newHarness(t,
			[]*tts.PendingUsage{pendingRow("c", 40*time.Second, "")},
			map[string]tts.GenerationLookup{"gen-c": {Status: tts.LookupFailed, Message: "HTTP 502"}},
		)
		result, err := NewService(deps, 25).Pass(context.Background())
		if err != nil {
			t.Fatalf("Pass error: %v", err)
		}
		if result != (PassResult{Events: 1, Failed: true, More: false}) {
			t.Fatalf("result = %+v", result)
		}
		wantEvents := []string{fmt.Sprintf("reschedule c +%d HTTP 502", tts.LookupRetry.Milliseconds())}
		if !reflect.DeepEqual(deps.events, wantEvents) {
			t.Fatalf("events = %v, want %v", deps.events, wantEvents)
		}
		if len(deps.sent) != 0 {
			t.Fatalf("sent = %+v, want none", deps.sent)
		}
	})

	t.Run("after fifteen minutes uses the list price", func(t *testing.T) {
		deps := newHarness(t,
			[]*tts.PendingUsage{pendingRow("d", tts.LookupGiveUp+time.Millisecond, "")},
			nil,
		)
		result, err := NewService(deps, 25).Pass(context.Background())
		if err != nil {
			t.Fatalf("Pass error: %v", err)
		}
		if result != (PassResult{Events: 1, Failed: false, More: false}) {
			t.Fatalf("result = %+v", result)
		}
		wantSent := []sentCall{{EntryID: "entry-d", Credits: 48, Characters: 32, CostUSD: 0.00041}}
		if !reflect.DeepEqual(deps.sent, wantSent) {
			t.Fatalf("sent = %+v, want %+v", deps.sent, wantSent)
		}
		if !reflect.DeepEqual(deps.events, []string{"remove d"}) {
			t.Fatalf("events = %v", deps.events)
		}
		if len(deps.logs) == 0 || deps.logs[0].Level != "error" ||
			deps.logs[0].Message != "OpenRouter never reported this voice line; using the list price" {
			t.Fatalf("logs = %+v", deps.logs)
		}
		details := deps.logs[0].Details
		if details["channelID"] != "42" || details["entryId"] != "entry-d" || details["generationId"] != "gen-d" ||
			details["costUsd"] != 0.00041 || details["reason"] != "generation not found" {
			t.Fatalf("fallback details = %+v", details)
		}
	})

	t.Run("after fifteen minutes a failed lookup still uses the list price", func(t *testing.T) {
		deps := newHarness(t,
			[]*tts.PendingUsage{pendingRow("f", tts.LookupGiveUp+time.Millisecond, "")},
			map[string]tts.GenerationLookup{"gen-f": {Status: tts.LookupFailed, Message: "HTTP 502"}},
		)
		result, err := NewService(deps, 25).Pass(context.Background())
		if err != nil {
			t.Fatalf("Pass error: %v", err)
		}
		if result.Failed {
			t.Fatalf("fallback after give-up should not mark the pass failed: %+v", result)
		}
		if len(deps.sent) != 1 || deps.sent[0].CostUSD != 0.00041 {
			t.Fatalf("sent = %+v", deps.sent)
		}
		if deps.logs[0].Details["reason"] != "HTTP 502" {
			t.Fatalf("fallback reason = %+v", deps.logs[0].Details)
		}
	})
}

func TestPassKeepsPolarFailureParkedAndRetriesLater(t *testing.T) {
	deps := newHarness(t,
		[]*tts.PendingUsage{pendingRow("e", 40*time.Second, "")},
		map[string]tts.GenerationLookup{"gen-e": {Status: tts.LookupFound, CostUSD: 0.00041}},
	)
	deps.sendResult = DeliveryResult{Recorded: false, Message: "Polar down"}
	result, err := NewService(deps, 25).Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if result != (PassResult{Events: 1, Failed: true, More: false}) {
		t.Fatalf("result = %+v", result)
	}
	if len(deps.sent) != 1 {
		t.Fatalf("sent = %+v, want one attempt", deps.sent)
	}
	wantEvents := []string{fmt.Sprintf("reschedule e +%d Polar down", tts.DeliveryRetry.Milliseconds())}
	if !reflect.DeepEqual(deps.events, wantEvents) {
		t.Fatalf("events = %v, want %v", deps.events, wantEvents)
	}
	if len(deps.logs) != 1 || deps.logs[0].Level != "error" ||
		deps.logs[0].Message != "Voice usage could not be sent to Polar; retrying" {
		t.Fatalf("logs = %+v", deps.logs)
	}
	details := deps.logs[0].Details
	if details["channelID"] != "42" || details["entryId"] != "entry-e" || details["attempts"] != int64(1) || details["error"] != "Polar down" {
		t.Fatalf("delivery details = %+v", details)
	}
}

func TestPassIsBoundedAndReportsMoreLinesDue(t *testing.T) {
	rows := make([]*tts.PendingUsage, 4)
	lookups := make(map[string]tts.GenerationLookup, len(rows))
	for index := range rows {
		rows[index] = pendingRow(fmt.Sprintf("r%d", index), 40*time.Second, "")
		lookups[rows[index].GenerationID] = tts.GenerationLookup{Status: tts.LookupFound, CostUSD: 0.0001}
	}
	deps := newHarness(t, rows, lookups)
	svc := NewService(deps, 3)
	first, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("first Pass error: %v", err)
	}
	if first != (PassResult{Events: 3, Failed: false, More: true}) {
		t.Fatalf("first = %+v", first)
	}
	second, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("second Pass error: %v", err)
	}
	if second != (PassResult{Events: 1, Failed: false, More: false}) {
		t.Fatalf("second = %+v", second)
	}
	if len(deps.sent) != 4 {
		t.Fatalf("sent %d lines, want 4", len(deps.sent))
	}
}

func TestPassDuringPolarOutageQueuesThenFlushesOnly(t *testing.T) {
	outage := newHarness(t,
		[]*tts.PendingUsage{pendingRow("q", 40*time.Second, "")},
		map[string]tts.GenerationLookup{"gen-q": {Status: tts.LookupFound, CostUSD: 0.00041}},
	)
	outage.sendResult = DeliveryResult{Recorded: false, Queued: true, Message: "Polar down"}
	outage.flushResult = DeliveryResult{Recorded: false, Message: "Polar down"}
	svc := NewService(outage, 25)
	first, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("first Pass error: %v", err)
	}
	if first != (PassResult{Events: 1, Failed: true, More: false}) {
		t.Fatalf("first = %+v", first)
	}
	wantFirst := []string{fmt.Sprintf("queued q +%d Polar down", tts.DeliveryRetry.Milliseconds())}
	if !reflect.DeepEqual(outage.events, wantFirst) {
		t.Fatalf("events = %v, want %v", outage.events, wantFirst)
	}
	if len(outage.sent) != 1 {
		t.Fatalf("sent = %+v", outage.sent)
	}
	if len(outage.logs) != 1 || outage.logs[0].Message != "Polar unavailable; the voice usage waits in the durable queue" {
		t.Fatalf("logs = %+v", outage.logs)
	}

	outage.due["q"] = testNow
	second, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("second Pass error: %v", err)
	}
	if second != (PassResult{Events: 1, Failed: true, More: false}) {
		t.Fatalf("second = %+v", second)
	}
	if len(outage.sent) != 1 {
		t.Fatalf("queued line was sent again: %+v", outage.sent)
	}
	wantTail := []string{
		"flush 42",
		fmt.Sprintf("reschedule q +%d Polar down", tts.DeliveryRetry.Milliseconds()),
	}
	if !reflect.DeepEqual(outage.events[1:], wantTail) {
		t.Fatalf("queued retry events = %v, want %v", outage.events[1:], wantTail)
	}

	recoveredRow := pendingRow("r", 40*time.Second, "")
	recoveredRow.Queued = true
	recovered := newHarness(t, []*tts.PendingUsage{recoveredRow}, nil)
	result, err := NewService(recovered, 25).Pass(context.Background())
	if err != nil {
		t.Fatalf("recovered Pass error: %v", err)
	}
	if result != (PassResult{Events: 1, Failed: false, More: false}) {
		t.Fatalf("recovered = %+v", result)
	}
	if len(recovered.sent) != 0 {
		t.Fatalf("queued recovered line was sent again: %+v", recovered.sent)
	}
	if !reflect.DeepEqual(recovered.events, []string{"flush 42", "remove r"}) {
		t.Fatalf("recovered events = %v", recovered.events)
	}
	if len(recovered.logs) != 1 || recovered.logs[0].Details["count"] != 1 || recovered.logs[0].Details["fromProvider"] != 0 {
		t.Fatalf("recovered logs = %+v", recovered.logs)
	}
}

func TestPassStopsOnDependencyError(t *testing.T) {
	deps := newHarness(t, []*tts.PendingUsage{pendingRow("z", 40*time.Second, "")}, nil)
	deps.lookupErrors["gen-z"] = errors.New("lookup exploded")
	result, err := NewService(deps, 25).Pass(context.Background())
	if err == nil || err.Error() != "lookup exploded" {
		t.Fatalf("error = %v, want lookup exploded", err)
	}
	if result.Events != 1 || len(deps.events) != 0 || len(deps.sent) != 0 {
		t.Fatalf("result = %+v events = %v sent = %+v", result, deps.events, deps.sent)
	}
}

func TestPassPreservesMultibyteStoredCountsAndListPrice(t *testing.T) {
	text := "¡Olé ñandú! 😀 ¿Qué tal, mañana?"
	row := pendingRow("utf", tts.LookupGiveUp+time.Second, "")
	row.Bytes = int64(len(text))
	row.Characters = 32
	row.Credits = 48
	row.Usage = map[string]any{
		"source":    "chat",
		"quantity":  int64(32),
		"unit":      "characters",
		"provider":  "fish",
		"receipt":   map[string]any{"model": "fish-audio/drama-3", "voice": "goz"},
		"requestId": "request-utf",
	}
	if len(text) != 41 {
		t.Fatalf("fixture bytes = %d, want 41", len(text))
	}
	deps := newHarness(t, []*tts.PendingUsage{row}, nil)
	result, err := NewService(deps, 25).Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if result.Failed {
		t.Fatalf("result = %+v, want clean fallback", result)
	}
	wantSent := []sentCall{{EntryID: "entry-utf", Credits: 48, Characters: 32, CostUSD: 0.00041}}
	if !reflect.DeepEqual(deps.sent, wantSent) {
		t.Fatalf("sent = %+v, want %+v", deps.sent, wantSent)
	}
	if deps.logs[0].Details["costUsd"] != 0.00041 {
		t.Fatalf("fallback cost = %+v", deps.logs[0].Details)
	}
}

func TestHealthReportsBacklogAndOldestAge(t *testing.T) {
	oldest := testNow.Add(-90 * time.Second)
	deps := newHarness(t, nil, nil)
	deps.health = HealthCounts{Backlog: 5, Queued: 2, Oldest: &oldest}
	svc := NewService(deps, 25)
	values, err := svc.Health(context.Background())
	if err != nil {
		t.Fatalf("Health error: %v", err)
	}
	if values["backlog_lines"] != int64(5) || values["queued_lines"] != int64(2) || values["oldest_age_ms"] != int64(90000) {
		t.Fatalf("health = %+v", values)
	}

	deps.health = HealthCounts{Backlog: 0, Queued: 0, Oldest: nil}
	values, err = svc.Health(context.Background())
	if err != nil {
		t.Fatalf("empty Health error: %v", err)
	}
	if values["oldest_age_ms"] != nil {
		t.Fatalf("empty oldest_age_ms = %+v, want nil", values["oldest_age_ms"])
	}

	deps.healthErr = errors.New("mongo down")
	values, err = svc.Health(context.Background())
	if err == nil || err.Error() != "mongo down" || values != nil {
		t.Fatalf("health error = %v values = %+v", err, values)
	}
}
