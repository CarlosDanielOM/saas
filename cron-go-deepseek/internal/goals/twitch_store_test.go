package goals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func twitchStoreRaw(current any, extra map[string]any) map[string]any {
	raw := map[string]any{
		"id":             "g1",
		"type":           "follow",
		"description":    "Road to 500",
		"current_amount": current,
		"target_amount":  float64(500),
		"started_at":     time.Date(2026, 11, 7, 11, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
	}
	for key, value := range extra {
		raw[key] = value
	}
	return raw
}

func TestEncodeWidgetSessionRefresh(t *testing.T) {
	got := string(EncodeWidgetSessionRefresh("channel", 12345))
	want := `{"channel":"channel","type":"session.refresh","data":{},"timestamp":12345}`
	if got != want {
		t.Fatalf("payload = %q, want %q", got, want)
	}
	multibyte := string(EncodeWidgetSessionRefresh("ñ😀", 12345))
	if !strings.Contains(multibyte, `"channel":"ñ😀"`) || !strings.Contains(multibyte, `"data":{}`) {
		t.Fatalf("multibyte payload = %q", multibyte)
	}
}

func TestApplyTwitchGoalEventStoreAndRefresh(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	channel := "channel"
	store := newFakeStore()
	client, _, publisher, _ := newGoalTestClient(store, now)
	at := func(offset int64) string {
		return time.UnixMilli(now + offset).UTC().Format("2006-01-02T15:04:05.000Z")
	}

	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(420), nil), at(-1000), "r1"); err != nil {
		t.Fatal(err)
	}
	if len(publisher.calls) != 1 || publisher.calls[0].channel != channel || publisher.calls[0].timestamp != now {
		t.Fatalf("publisher calls = %#v", publisher.calls)
	}
	stored, err := client.ReadTwitchGoals(ctx, channel)
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || len(stored.Goals) != 1 || stored.Goals[0].Current != 420 || len(stored.Receipts) != 1 || stored.Receipts[0] != "r1" {
		t.Fatalf("stored = %#v", stored)
	}
	document := store.twitchStates[channel+":twitchgoals"]
	if document.Revision != 1 {
		t.Fatalf("revision = %d, want 1", document.Revision)
	}
	// Duplicate receipt changes nothing and does not refresh.
	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(420), nil), at(-1000), "r1"); err != nil {
		t.Fatal(err)
	}
	if store.twitchStates[channel+":twitchgoals"].Revision != 1 || len(publisher.calls) != 1 {
		t.Fatalf("duplicate wrote state: rev=%d publisher=%d", store.twitchStates[channel+":twitchgoals"].Revision, len(publisher.calls))
	}
	// Same visible fields still persist the newer event but do not refresh widgets.
	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(420), nil), at(0), "r2"); err != nil {
		t.Fatal(err)
	}
	if store.twitchStates[channel+":twitchgoals"].Revision != 2 || len(publisher.calls) != 1 {
		t.Fatalf("invisible update: rev=%d publisher=%d", store.twitchStates[channel+":twitchgoals"].Revision, len(publisher.calls))
	}
	// A visible change refreshes.
	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(430), nil), at(1000), "r3"); err != nil {
		t.Fatal(err)
	}
	if len(publisher.calls) != 2 {
		t.Fatalf("visible change publisher = %#v", publisher.calls)
	}
	// End changes status to ended and refreshes.
	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.end", twitchStoreRaw(float64(500), map[string]any{
		"is_achieved": true, "ended_at": at(2000),
	}), at(2000), "r4"); err != nil {
		t.Fatal(err)
	}
	if len(publisher.calls) != 3 {
		t.Fatalf("end publisher = %#v", publisher.calls)
	}
	stored, _ = client.ReadTwitchGoals(ctx, channel)
	if stored.Goals[0].Phase != TwitchGoalPhaseEnded || stored.Goals[0].Achieved == nil || !*stored.Goals[0].Achieved {
		t.Fatalf("ended state = %#v", stored.Goals[0])
	}
	// Older event is ignored.
	beforeRevision := store.twitchStates[channel+":twitchgoals"].Revision
	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(440), nil), at(-5000), "r5"); err != nil {
		t.Fatal(err)
	}
	if store.twitchStates[channel+":twitchgoals"].Revision != beforeRevision {
		t.Fatal("older event changed state")
	}
	// Publisher failures never fail event projection.
	publisher.err = errors.New("cache down")
	if err := client.ApplyTwitchGoalEvent(ctx, "other", "channel.goal.progress", twitchStoreRaw(float64(10), map[string]any{"id": "g2"}), at(0), "o1"); err != nil {
		t.Fatalf("publisher failure propagated: %v", err)
	}
	otherStored, err := client.ReadTwitchGoals(ctx, "other")
	if err != nil || otherStored == nil || len(otherStored.Goals) != 1 {
		t.Fatalf("other stored = %#v err=%v", otherStored, err)
	}
}

func TestApplyTwitchGoalEventCASRetryAndErrors(t *testing.T) {
	now := testNowMs()
	ctx := context.Background()
	channel := "cas"
	store := newFakeStore()
	client, _, publisher, _ := newGoalTestClient(store, now)
	at := time.UnixMilli(now).UTC().Format(time.RFC3339)
	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(420), nil), at, "r1"); err != nil {
		t.Fatal(err)
	}
	store.conflictTwitchUpdateOnce = true
	if err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(430), nil), time.UnixMilli(now+1000).UTC().Format(time.RFC3339), "r2"); err != nil {
		t.Fatalf("CAS retry error: %v", err)
	}
	stored := store.twitchStates[channel+":twitchgoals"]
	if stored.Revision != 3 || stored.State == nil || stored.State.Goals[0].Current != 430 {
		t.Fatalf("CAS retry state = rev %d %#v", stored.Revision, stored.State)
	}
	if len(publisher.calls) != 2 {
		t.Fatalf("CAS publisher = %#v", publisher.calls)
	}
	store.alwaysConflictTwitchUpdate = true
	err := client.ApplyTwitchGoalEvent(ctx, channel, "channel.goal.progress", twitchStoreRaw(float64(440), nil), time.UnixMilli(now+2000).UTC().Format(time.RFC3339), "r3")
	if err == nil || err.Error() != "Concurrent live state update; retry delivery" {
		t.Fatalf("persistent conflict error = %v", err)
	}

	// Provider errors propagate.
	store.failOn("ReadTwitchState", errors.New("read unavailable"))
	if err := client.ApplyTwitchGoalEvent(ctx, "missing", "channel.goal.progress", twitchStoreRaw(float64(1), map[string]any{"id": "g9"}), at, "r9"); err == nil || !strings.Contains(err.Error(), "read unavailable") {
		t.Fatalf("read error = %v", err)
	}
	if _, err := client.ReadTwitchGoals(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "read unavailable") {
		t.Fatalf("ReadTwitchGoals error = %v", err)
	}
	// Parse errors happen before touching the store.
	if err := client.ApplyTwitchGoalEvent(ctx, "missing", "channel.goal.progress", twitchStoreRaw(float64(1), map[string]any{"id": "a.b"}), at, "bad"); err == nil || !strings.Contains(err.Error(), "Invalid Twitch goal id") {
		t.Fatalf("parse error = %v", err)
	} else if strings.Contains(err.Error(), "read unavailable") {
		t.Fatalf("parse error hit store: %v", err)
	}
	delete(store.fail, "ReadTwitchState")
	store.failOn("UpdateTwitchState", errors.New("update unavailable"))
	if err := client.ApplyTwitchGoalEvent(ctx, "cas", "channel.goal.progress", twitchStoreRaw(float64(450), nil), time.UnixMilli(now+3000).UTC().Format(time.RFC3339), "r4"); err == nil || !strings.Contains(err.Error(), "update unavailable") {
		t.Fatalf("update error = %v", err)
	}
}
