package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("follow-defense-baseline", defenseTestFollowDefenseBaseline)
}

func defenseSetDefaultSetAllowed(ctx context.Context, s *lab.Suite, allowed bool) error {
	rule, action := "-set", "deny"
	if allowed {
		rule, action = "+set", "restore"
		if ctx == nil {
			ctx = context.Background()
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
	}
	if err := s.Redis.Do(ctx, "ACL", "SETUSER", "default", rule).Err(); err != nil {
		return fmt.Errorf("baseline publish failure fixture could not %s default SET: %w", action, err)
	}
	return nil
}

func defenseTestFollowDefenseBaseline(ctx context.Context, s *lab.Suite) error {
	dry, err := defenseRunDry(ctx, s, nil, "baseline dry-run")
	if err != nil {
		return err
	}
	if dry.Stdout != "{\"worker\":\"follow-defense-baseline\"}\n" {
		return fmt.Errorf("baseline dry-run stdout = %q", dry.Stdout)
	}
	keys, err := s.Redis.Keys(ctx, "*").Result()
	if err != nil {
		return fmt.Errorf("dry-run redis keys: %w", err)
	}
	if len(keys) != 0 {
		return fmt.Errorf("baseline dry-run touched redis keys: %v", keys)
	}
	names, err := s.DB.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return fmt.Errorf("dry-run mongo collections: %w", err)
	}
	if len(names) != 0 {
		return fmt.Errorf("baseline dry-run touched mongo collections: %v", names)
	}

	now := time.Now().UTC()
	const dayMs = int64(86400_000)
	day := 24 * time.Hour
	endDay := time.UnixMilli((now.UnixMilli() / dayMs) * dayMs).UTC()
	channel := "defense-baseline-ch-ñ😀"
	noHistory := "defense-baseline-none-ñ"

	ledgers := s.DB.Collection("follow_relationship_ledgers")
	streams := s.DB.Collection("streamsessions")
	attacks := s.DB.Collection("follow_attack_logs")

	ledgerDocs := make([]any, 0, 8)
	for index := 1; index <= 7; index++ {
		followedAt := endDay.Add(-time.Duration(index)*day + 30*time.Second)
		ledgerDocs = append(ledgerDocs, bson.M{
			"platform":       "twitch",
			"follower_id":    fmt.Sprintf("defense-follower-%d", index),
			"follower_login": fmt.Sprintf("viewer%d", index),
			"followed_id":    channel,
			"followed_login": "canal-ñ😀",
			"status":         "active",
			"mutual":         false,
			"followed_at":    followedAt,
			"last_event_at":  followedAt,
			"created_at":     followedAt,
			"updated_at":     followedAt,
		})
	}
	// Today's ledger row must not enter the preceding 30 complete UTC days.
	ledgerDocs = append(ledgerDocs, bson.M{
		"platform":    "twitch",
		"follower_id": "defense-follower-today",
		"followed_id": channel,
		"status":      "active",
		"followed_at": endDay.Add(30 * time.Minute),
	})
	if _, err := ledgers.InsertMany(ctx, ledgerDocs); err != nil {
		return fmt.Errorf("seed ledgers: %w", err)
	}

	streamDocs := make([]any, 0, 31)
	for index := 1; index <= 30; index++ {
		started := endDay.Add(-time.Duration(index)*day + time.Hour)
		ended := started.Add(time.Hour)
		streamDocs = append(streamDocs, bson.M{
			"channelID":        channel,
			"channel":          "canal-ñ😀",
			"stream_id":        fmt.Sprintf("defense-stream-%d", index),
			"started_at":       started,
			"ended_at":         ended,
			"status":           "offline",
			"duration_minutes": int32(60),
			"follows":          int64(20000),
			"subs":             int64(0),
			"bits":             int64(0),
		})
	}
	// Today's much larger stream is outside the sample window.
	streamDocs = append(streamDocs, bson.M{
		"channelID":        channel,
		"stream_id":        "defense-stream-today",
		"started_at":       endDay.Add(time.Second),
		"ended_at":         endDay.Add(2 * time.Second),
		"status":           "offline",
		"duration_minutes": int32(60),
		"follows":          int64(1000000),
	})
	if _, err := streams.InsertMany(ctx, streamDocs); err != nil {
		return fmt.Errorf("seed streams: %w", err)
	}

	// Day 3 is excluded because an attack-mode log was created on it; a
	// non-attack log must not exclude another day.
	attackDocs := []any{
		bson.M{
			"targetChannelID": channel,
			"modeTriggered":   "attack",
			"triggeredBy":     "manual",
			"createdAt":       endDay.Add(-3*day + 12*time.Hour),
			"updatedAt":       endDay.Add(-3*day + 12*time.Hour),
		},
		bson.M{
			"targetChannelID": channel,
			"modeTriggered":   "silent",
			"triggeredBy":     "threshold",
			"createdAt":       endDay.Add(-4*day + 12*time.Hour),
			"updatedAt":       endDay.Add(-4*day + 12*time.Hour),
		},
	}
	if _, err := attacks.InsertMany(ctx, attackDocs); err != nil {
		return fmt.Errorf("seed attack logs: %w", err)
	}

	const dueKey = "follow:defense:baseline:due"
	start := time.Now().UTC()
	seedMs := start.UnixMilli()
	futureScore := float64(seedMs + 60*60*1000)
	if err := s.Redis.ZAdd(ctx, dueKey,
		redis.Z{Score: float64(seedMs - 1000), Member: channel},
		redis.Z{Score: futureScore, Member: noHistory},
	).Err(); err != nil {
		return fmt.Errorf("seed due zset: %w", err)
	}

	runStarted := time.Now().UTC()
	if _, err := defenseRunOK(ctx, s, nil, "baseline positive run"); err != nil {
		return err
	}
	runEnded := time.Now().UTC()

	cacheKey := "follow:defense:baseline:" + channel
	raw, err := s.Redis.Get(ctx, cacheKey).Result()
	if err != nil {
		return fmt.Errorf("baseline cache %s: %w", cacheKey, err)
	}
	decoded, err := defenseDecodeJSON(raw)
	if err != nil {
		return fmt.Errorf("baseline cache JSON: %w", err)
	}
	expectedKeys := []string{"calculatedAt", "averageDaily", "averageStream", "sampleDays", "streamCount", "excludedDays", "attackThreshold"}
	if len(decoded) != len(expectedKeys) {
		return fmt.Errorf("baseline keys = %v, want %v", decoded, expectedKeys)
	}
	for _, key := range expectedKeys {
		if _, ok := decoded[key]; !ok {
			return fmt.Errorf("baseline missing key %q in %v", key, decoded)
		}
	}
	calculatedAt, ok := defenseJSONNumber(decoded["calculatedAt"])
	if !ok || calculatedAt < float64(runStarted.UnixMilli()-2000) || calculatedAt > float64(runEnded.UnixMilli()+2000) {
		return fmt.Errorf("calculatedAt = %v, want near run window", decoded["calculatedAt"])
	}
	checks := map[string]float64{
		"averageDaily":    20000,
		"averageStream":   20000,
		"sampleDays":      29,
		"streamCount":     29,
		"excludedDays":    1,
		"attackThreshold": 40000,
	}
	for key, want := range checks {
		got, ok := defenseJSONNumber(decoded[key])
		if !ok || got != want {
			return fmt.Errorf("baseline %s = %v, want %v", key, decoded[key], want)
		}
	}
	ttl, err := s.Redis.TTL(ctx, cacheKey).Result()
	if err != nil {
		return fmt.Errorf("baseline ttl: %w", err)
	}
	if ttl < 6*24*time.Hour || ttl > 7*24*time.Hour+time.Minute {
		return fmt.Errorf("baseline ttl = %s, want just over 6d and at most 7d", ttl)
	}
	score, exists, err := defenseZScore(ctx, s.Redis, dueKey, channel)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("due member disappeared instead of rescheduling")
	}
	if score < float64(runStarted.UnixMilli()+3600_000-2000) || score > float64(runEnded.UnixMilli()+3600_000+2000) {
		return fmt.Errorf("baseline reschedule score = %.0f, want about +1h", score)
	}
	noHistoryScore, exists, err := defenseZScore(ctx, s.Redis, dueKey, noHistory)
	if err != nil {
		return err
	}
	if !exists || noHistoryScore != futureScore {
		return fmt.Errorf("future due member rewritten: exists=%v score=%v want %v", exists, noHistoryScore, futureScore)
	}

	// Idle rerun performs no state rewrite.
	beforeIdle := raw
	if _, err := defenseRunOK(ctx, s, nil, "baseline idle restart"); err != nil {
		return err
	}
	afterIdle, err := s.Redis.Get(ctx, cacheKey).Result()
	if err != nil {
		return err
	}
	if afterIdle != beforeIdle {
		return fmt.Errorf("idle baseline rerun rewrote cache: %q -> %q", beforeIdle, afterIdle)
	}

	// No history yields attackThreshold null, never a fixed default.
	if err := s.Redis.ZAdd(ctx, dueKey, redis.Z{Score: float64(time.Now().UnixMilli() - 1000), Member: noHistory}).Err(); err != nil {
		return fmt.Errorf("reschedule no-history due: %w", err)
	}
	if _, err := defenseRunOK(ctx, s, nil, "baseline no-history run"); err != nil {
		return err
	}
	noRaw, err := s.Redis.Get(ctx, "follow:defense:baseline:"+noHistory).Result()
	if err != nil {
		return fmt.Errorf("no-history baseline: %w", err)
	}
	noDecoded, err := defenseDecodeJSON(noRaw)
	if err != nil {
		return err
	}
	if len(noDecoded) != len(expectedKeys) {
		return fmt.Errorf("no-history baseline keys = %v", noDecoded)
	}
	threshold, present := noDecoded["attackThreshold"]
	if !present || threshold != nil {
		return fmt.Errorf("no-history attackThreshold = %v (present=%v), want null", threshold, present)
	}
	for _, key := range []string{"averageDaily", "averageStream", "sampleDays", "streamCount", "excludedDays"} {
		got, ok := defenseJSONNumber(noDecoded[key])
		if !ok || got != 0 {
			return fmt.Errorf("no-history %s = %v, want 0", key, noDecoded[key])
		}
	}
	if _, ok := defenseJSONNumber(noDecoded["calculatedAt"]); !ok {
		return fmt.Errorf("no-history calculatedAt = %v", noDecoded["calculatedAt"])
	}

	// Publish failure records phases, exits nonzero, keeps the retry receipt,
	// and a fresh process completes the same channel after the receipt due time.
	// Redis SET replaces a key of any type, so a wrong-type cache key does not
	// fail the publish. Deny SET on the disposable default ACL user so the
	// worker's read and due claim succeed while publish fails, keeping the
	// wrong-type key in place to prove publish never changed it, then restore
	// SET for the retry run.
	if err := s.Redis.Del(ctx, cacheKey).Err(); err != nil {
		return fmt.Errorf("clear baseline cache for failure case: %w", err)
	}
	if err := s.Redis.RPush(ctx, cacheKey, "wrong-type-ñ😀").Err(); err != nil {
		return fmt.Errorf("seed wrong-type baseline key: %w", err)
	}
	if err := s.Redis.ZAdd(ctx, dueKey, redis.Z{Score: float64(time.Now().UnixMilli() - 1000), Member: channel}).Err(); err != nil {
		return fmt.Errorf("seed due failure: %w", err)
	}
	if err := defenseSetDefaultSetAllowed(ctx, s, false); err != nil {
		return err
	}
	setRestored := false
	restoreSet := func() error {
		if setRestored {
			return nil
		}
		setRestored = true
		return defenseSetDefaultSetAllowed(ctx, s, true)
	}
	defer func() { _ = restoreSet() }()
	failStart := time.Now().UTC()
	failResult, failErr := defenseRunExpectExit(ctx, s, nil, "baseline publish failure")
	failEnd := time.Now().UTC()
	if err := restoreSet(); err != nil {
		return err
	}
	if failErr != nil {
		return failErr
	}
	if !strings.Contains(strings.ToUpper(failResult.Stdout+failResult.Stderr), "NOPERM") {
		return fmt.Errorf("baseline publish failure output missing NOPERM: exit=%d stdout=%q stderr=%q", failResult.ExitCode, failResult.Stdout, failResult.Stderr)
	}
	keyType, err := defenseKeyType(ctx, s.Redis, cacheKey)
	if err != nil {
		return err
	}
	if keyType != "list" {
		return fmt.Errorf("failed baseline publish changed key type to %q", keyType)
	}
	claimScore, exists, err := defenseZScore(ctx, s.Redis, dueKey, channel)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("failed baseline refresh dropped retry receipt")
	}
	if claimScore < float64(failStart.UnixMilli()+55_000) || claimScore > float64(failEnd.UnixMilli()+65_000) {
		return fmt.Errorf("retry receipt score = %.0f, want about +60s", claimScore)
	}

	// Fix the cache key and simulate the claim receipt becoming due again.
	if err := s.Redis.Del(ctx, cacheKey).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, dueKey, redis.Z{Score: float64(time.Now().UnixMilli() - 1000), Member: channel}).Err(); err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, nil, "baseline retry run"); err != nil {
		return err
	}
	retryRaw, err := s.Redis.Get(ctx, cacheKey).Result()
	if err != nil {
		return fmt.Errorf("baseline retry cache missing: %w", err)
	}
	retryDecoded, err := defenseDecodeJSON(retryRaw)
	if err != nil {
		return err
	}
	if retryDecoded["attackThreshold"] != float64(40000) {
		return fmt.Errorf("baseline retry attackThreshold = %v, want 40000", retryDecoded["attackThreshold"])
	}
	retryScore, exists, err := defenseZScore(ctx, s.Redis, dueKey, channel)
	if err != nil {
		return err
	}
	if !exists || retryScore < float64(time.Now().UnixMilli()+3600_000-10_000) {
		return fmt.Errorf("baseline retry was not rescheduled one hour out: exists=%v score=%v", exists, retryScore)
	}
	return nil
}
