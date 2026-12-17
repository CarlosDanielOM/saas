package ledger

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

type fakePacingClock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *fakePacingClock) Now() time.Time { return c.now }

func (c *fakePacingClock) Sleep(_ context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func TestRequestLimiterWaitsBetweenTurns(t *testing.T) {
	start := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := &fakePacingClock{now: start}
	limiter := NewRequestLimiter(time.Second, clock)

	if err := limiter.WaitTurn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(clock.sleeps) != 0 {
		t.Fatalf("first turn slept: %v", clock.sleeps)
	}
	if err := limiter.WaitTurn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clock.sleeps, []time.Duration{time.Second}) {
		t.Fatalf("second turn sleeps = %v", clock.sleeps)
	}
	clock.now = clock.now.Add(3 * time.Second)
	if err := limiter.WaitTurn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(clock.sleeps) != 1 {
		t.Fatalf("turn after processing gap slept again: %v", clock.sleeps)
	}
	var nilLimiter *RequestLimiter
	if err := nilLimiter.WaitTurn(context.Background()); err != nil {
		t.Fatalf("nil limiter: %v", err)
	}
}

func TestDelayToNextUTCMidnight(t *testing.T) {
	loc := time.FixedZone("offset", 5*3600)
	now := time.Date(2026, 12, 17, 18, 59, 59, 500000000, loc) // 13:59:59.5 UTC
	delay := DelayToNextUTCMidnight(now)
	want := 10*time.Hour + 500*time.Millisecond
	if delay != want {
		t.Fatalf("delay = %s, want %s", delay, want)
	}
	next := NextUTCMidnight(now)
	if next.UTC().Format(time.RFC3339Nano) != "2026-12-18T00:00:00Z" {
		t.Fatalf("next = %s", next.UTC())
	}
	atMidnight := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	if got := DelayToNextUTCMidnight(atMidnight); got != 24*time.Hour {
		t.Fatalf("midnight delay = %s", got)
	}
}

func TestChannelIDsFromUsersEligibility(t *testing.T) {
	users := []bson.M{
		{"_id": "u1", "accounts": bson.A{
			bson.M{"type": "twitch", "id": "  ch-ñ  ", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": "enc"}},
			bson.M{"type": "twitch", "id": "dup", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": "a"}},
			bson.M{"type": "twitch", "id": "inactive", "actived": false, "has_permissions": true, "refresh_token": bson.M{"content": "a"}},
			bson.M{"type": "twitch", "id": "noperm", "actived": true, "has_permissions": false, "refresh_token": bson.M{"content": "a"}},
			bson.M{"type": "twitch", "id": "norefresh", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": ""}},
			bson.M{"type": "youtube", "id": "yt", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": "a"}},
			bson.M{"type": "twitch", "id": "   ", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": "a"}},
		}},
		{"_id": "u2", "accounts": bson.A{
			bson.M{"type": "twitch", "id": "dup", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": "b"}},
			bson.M{"type": "twitch", "id": "\uFEFFch-世界\u00a0", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": "c"}},
			bson.M{"type": "twitch", "id": "flagstring", "actived": "true", "has_permissions": "true", "refresh_token": bson.M{"content": "c"}},
		}},
	}
	got := ChannelIDsFromUsers(users)
	want := []string{"ch-ñ", "dup", "ch-世界", "flagstring"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ChannelIDsFromUsers = %#v, want %#v", got, want)
	}
}

func TestStreamerFromUser(t *testing.T) {
	user := bson.M{"accounts": bson.A{
		bson.M{"type": "twitch", "id": "other", "name": "Other", "has_permissions": true},
		bson.M{"type": "twitch", "id": "ch-ñ", "name": "  Streamer 世界  ", "has_permissions": true},
	}}
	streamer := StreamerFromUser(user, "ch-ñ")
	if !streamer.Exists || streamer.Login != "Streamer 世界" || !streamer.HasPermissions {
		t.Fatalf("streamer = %+v", streamer)
	}
	denied := StreamerFromUser(bson.M{"accounts": bson.A{
		bson.M{"type": "twitch", "id": "ch", "name": "S", "has_permissions": false},
	}}, "ch")
	if !denied.Exists || denied.HasPermissions {
		t.Fatalf("denied = %+v", denied)
	}
	if missing := StreamerFromUser(bson.M{"accounts": bson.A{bson.M{"type": "youtube", "id": "ch"}}}, "ch"); missing.Exists {
		t.Fatalf("missing = %+v", missing)
	}
	if missing := StreamerFromUser(nil, "ch"); missing.Exists {
		t.Fatalf("nil = %+v", missing)
	}
}

func TestFollowLedgerDedupeKeyAndEnqueueInput(t *testing.T) {
	if got := FollowLedgerDedupeKey("  ch-ñ  "); got != "cron:jobs:dedupe:follow-ledger-sync:ch-ñ" {
		t.Fatalf("dedupe key = %q", got)
	}
	if got := FollowLedgerDedupeKey("   "); got != "cron:jobs:dedupe:follow-ledger-sync:" {
		t.Fatalf("blank dedupe key = %q", got)
	}
	input, baseKey, valid, err := BuildFollowLedgerEnqueueInput(platform.MapVars{}, "  ch-ñ ", "  ", "  user  ")
	if err != nil {
		t.Fatal(err)
	}
	if !valid || baseKey != "cron:jobs:dedupe:follow-ledger-sync:ch-ñ" {
		t.Fatalf("valid=%v baseKey=%q", valid, baseKey)
	}
	want := struct {
		Job           string
		ChannelID     string
		AccountID     string
		RequestedBy   string
		DedupeSeconds int
		DedupeToken   string
		Data          map[string]any
	}{
		Job: JobName, ChannelID: "ch-ñ", AccountID: "ch-ñ", RequestedBy: "  user  ",
		DedupeSeconds: 900, DedupeToken: "follow-ledger-sync:ch-ñ",
		Data: map[string]any{"reason": "manual_request", "type": JobName},
	}
	if input.Job != want.Job || input.ChannelID != want.ChannelID || input.AccountID != want.AccountID ||
		input.RequestedBy != want.RequestedBy || input.DedupeSeconds != want.DedupeSeconds ||
		input.DedupeToken != want.DedupeToken || !reflect.DeepEqual(input.Data, want.Data) {
		t.Fatalf("input = %+v", input)
	}
	clamped, _, valid, err := BuildFollowLedgerEnqueueInput(platform.MapVars{"FOLLOW_LEDGER_QUEUE_DEDUPE_SECONDS": "12"}, "ch", "  manual ", "")
	if err != nil || !valid || clamped.DedupeSeconds != 60 || clamped.Data["reason"] != "manual" {
		t.Fatalf("clamped=%+v valid=%v err=%v", clamped, valid, err)
	}
	custom, _, _, err := BuildFollowLedgerEnqueueInput(platform.MapVars{"FOLLOW_LEDGER_QUEUE_DEDUPE_SECONDS": "1200"}, "ch", "r", "")
	if err != nil || custom.DedupeSeconds != 1200 {
		t.Fatalf("custom=%+v err=%v", custom, err)
	}
	if _, _, valid, err := BuildFollowLedgerEnqueueInput(platform.MapVars{}, " \u00a0 ", "r", ""); err != nil || valid {
		t.Fatalf("blank channel valid=%v err=%v", valid, err)
	}
	result, err := EnqueueFollowLedgerSyncJob(context.Background(), nil, platform.MapVars{}, "  ", "r", "")
	if err != nil || result.Enqueued || result.Message != "Invalid channel ID" || result.DedupeKey != "" {
		t.Fatalf("invalid enqueue result=%+v err=%v", result, err)
	}
}

func TestQueueWireRoundTripMultibyte(t *testing.T) {
	raw := `{"id":"job-1","job":"follow-ledger-sync","requestedAt":"2026-12-17T00:00:00.000Z","channelID":"ch-ñ","data":{"reason":"sync 世界 😀","type":"follow-ledger-sync"},"dedupeKey":"cron:jobs:dedupe:follow-ledger-sync:ch-ñ"}`
	job, ok := queue.Parse(raw)
	if !ok {
		t.Fatal("parse failed")
	}
	serialized, err := queue.Serialize(job)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(serialized, "sync 世界 😀") || strings.Contains(serialized, `\u`) {
		t.Fatalf("serialized = %s", serialized)
	}
	reparsed, ok := queue.Parse(serialized)
	if !ok || !reflect.DeepEqual(reparsed.Data, job.Data) || reparsed.ChannelID != "ch-ñ" {
		t.Fatalf("reparsed = %+v ok=%v", reparsed, ok)
	}
}
