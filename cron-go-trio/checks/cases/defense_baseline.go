package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"dimacron/checks/lab"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("follow-defense-baseline", defenseCheckFollowDefenseBaseline) }

type defenseBaselineDoc struct {
	CalculatedAt    float64  `json:"calculatedAt"`
	AverageDaily    float64  `json:"averageDaily"`
	AverageStream   float64  `json:"averageStream"`
	SampleDays      int      `json:"sampleDays"`
	StreamCount     int      `json:"streamCount"`
	ExcludedDays    int      `json:"excludedDays"`
	AttackThreshold *float64 `json:"attackThreshold"`
}

func defenseReadBaseline(ctx context.Context, s *lab.Suite, channelID string) (defenseBaselineDoc, error) {
	var out defenseBaselineDoc
	raw, err := s.Redis.Get(ctx, "follow:defense:baseline:"+channelID).Result()
	if err != nil {
		return out, fmt.Errorf("read baseline %s: %w", channelID, err)
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return out, fmt.Errorf("decode baseline %s: %w", channelID, err)
	}
	return out, nil
}

func defenseCheckFollowDefenseBaseline(ctx context.Context, s *lab.Suite) error {
	d := defenseCase{ctx, s}
	const (
		dueKey   = "follow:defense:baseline:due"
		chFuture = "base-future-300"
		chLarge  = "base-large-301"
		chSparse = "base-sparse-302"
		chSmall  = "base-small-303"
	)

	now := time.Now().UTC().Truncate(time.Millisecond)
	nowMs := now.UnixMilli()
	utcToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	// 1. Future-due channel is a no-op via real binary --once.
	futureScore := float64(nowMs + 10*60_000)
	if err := s.Redis.ZAdd(ctx, dueKey, redis.Z{Score: futureScore, Member: chFuture}).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once future-only: %w", err)
	}
	gotFuture, ok, err := d.zScore(dueKey, chFuture)
	if err != nil {
		return err
	}
	if !ok || !defenseNear(gotFuture, futureScore, 1) {
		return fmt.Errorf("future channel score altered: present=%v score=%.0f", ok, gotFuture)
	}
	if err := d.absentKeys("follow:defense:baseline:" + chFuture); err != nil {
		return err
	}

	// 2. Large channel: 30 prior days (1 attack day excluded -> 29 clean days * 20,000 = 20,000 avg -> 40,000 threshold).
	// Include today stream, live stream, zero-duration stream, and protection-only log (must not exclude day).
	streams := make([]bson.M, 0, 35)
	for i := 1; i <= 30; i++ {
		dayStart := utcToday.Add(-time.Duration(i) * defenseDay)
		follows := 20000
		if i == 2 {
			follows = 10_000_000 // spike on the excluded attack day
		}
		streams = append(streams, bson.M{
			"channelID": chLarge, "stream_id": fmt.Sprintf("large-s-%d", i),
			"started_at": dayStart.Add(time.Hour), "ended_at": dayStart.Add(2 * time.Hour),
			"status": "offline", "duration_minutes": 60, "follows": follows,
		})
	}
	streams = append(streams,
		// Today's stream must be excluded (started_at >= utcToday).
		bson.M{"channelID": chLarge, "stream_id": "large-today", "started_at": utcToday.Add(time.Second), "ended_at": utcToday.Add(2 * time.Second), "status": "offline", "duration_minutes": 60, "follows": 1_000_000},
		// Live stream must be excluded.
		bson.M{"channelID": chLarge, "stream_id": "large-live", "started_at": utcToday.Add(-3*defenseDay + 3*time.Hour), "ended_at": nil, "status": "live", "duration_minutes": 60, "follows": 500_000},
		// Zero-duration offline stream must be excluded.
		bson.M{"channelID": chLarge, "stream_id": "large-zero", "started_at": utcToday.Add(-4*defenseDay + 3*time.Hour), "ended_at": utcToday.Add(-4*defenseDay + 3*time.Hour), "status": "offline", "duration_minutes": 0, "follows": 500_000},
	)
	if _, err := s.DB.Collection("streamsessions").InsertMany(ctx, streams); err != nil {
		return fmt.Errorf("seed large streams: %w", err)
	}
	ledgers := make([]bson.M, 0, 7)
	for i := 1; i <= 7; i++ {
		at := utcToday.Add(-time.Duration(i)*defenseDay + 10*time.Minute)
		ledgers = append(ledgers, bson.M{
			"platform": "twitch", "followed_id": chLarge, "follower_id": fmt.Sprintf("hl-%d", i),
			"status": "active", "followed_at": at, "last_event_at": at,
		})
	}
	if _, err := s.DB.Collection("follow_relationship_ledgers").InsertMany(ctx, ledgers); err != nil {
		return fmt.Errorf("seed large ledgers: %w", err)
	}
	// Attack log on day -2 (excluded) and protection log on day -3 (must NOT be excluded).
	if _, err := s.DB.Collection("follow_attack_logs").InsertMany(ctx, []bson.M{
		{
			"targetChannelID": chLarge, "modeTriggered": "attack", "triggeredBy": "threshold",
			"createdAt": utcToday.Add(-2*defenseDay + 4*time.Hour),
		},
		{
			"targetChannelID": chLarge, "modeTriggered": "protection", "triggeredBy": "threshold",
			"createdAt": utcToday.Add(-3*defenseDay + 4*time.Hour),
		},
	}); err != nil {
		return fmt.Errorf("seed attack logs: %w", err)
	}
	if err := s.Redis.ZAdd(ctx, dueKey, redis.Z{Score: float64(nowMs - 5_000), Member: chLarge}).Err(); err != nil {
		return err
	}

	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once large baseline: %w", err)
	}
	large, err := defenseReadBaseline(ctx, s, chLarge)
	if err != nil {
		return err
	}
	if large.ExcludedDays != 1 || large.SampleDays != 29 || large.StreamCount != 29 ||
		!defenseNear(large.AverageDaily, 20000, 1e-6) || !defenseNear(large.AverageStream, 20000, 1e-6) ||
		large.AttackThreshold == nil || !defenseNear(*large.AttackThreshold, 40000, 1e-6) ||
		large.CalculatedAt < float64(nowMs-5_000) {
		return fmt.Errorf("unexpected large baseline: %+v", large)
	}
	largeScore, ok, err := d.zScore(dueKey, chLarge)
	if err != nil {
		return err
	}
	if !ok || largeScore < float64(nowMs+55*60_000) || largeScore > float64(nowMs+65*60_000) {
		return fmt.Errorf("large channel must reschedule ~1h ahead, got present=%v score=%.0f", ok, largeScore)
	}
	if err := d.keyTTLBetween("follow:defense:baseline:"+chLarge, 6*defenseDay+23*time.Hour, 7*defenseDay+time.Minute); err != nil {
		return err
	}

	// 3. Bounded one-channel-per-pass + sparse history (null threshold) + small channel floor (500).
	sparseStreams := make([]bson.M, 0, 6)
	for i := 1; i <= 6; i++ {
		dayStart := utcToday.Add(-time.Duration(i) * defenseDay)
		sparseStreams = append(sparseStreams, bson.M{
			"channelID": chSparse, "stream_id": fmt.Sprintf("sparse-%d", i),
			"started_at": dayStart.Add(time.Hour), "ended_at": dayStart.Add(2 * time.Hour),
			"status": "offline", "duration_minutes": 45, "follows": 1000,
		})
	}
	smallStreams := make([]bson.M, 0, 3)
	for i := 1; i <= 3; i++ {
		dayStart := utcToday.Add(-time.Duration(i) * defenseDay)
		smallStreams = append(smallStreams, bson.M{
			"channelID": chSmall, "stream_id": fmt.Sprintf("small-%d", i),
			"started_at": dayStart.Add(time.Hour), "ended_at": dayStart.Add(2 * time.Hour),
			"status": "offline", "duration_minutes": 30, "follows": 1,
		})
	}
	if _, err := s.DB.Collection("streamsessions").InsertMany(ctx, append(sparseStreams, smallStreams...)); err != nil {
		return err
	}
	smallLedgers := make([]bson.M, 0, 7)
	for i := 1; i <= 7; i++ {
		at := utcToday.Add(-time.Duration(i)*defenseDay + 30*time.Minute)
		smallLedgers = append(smallLedgers, bson.M{
			"platform": "twitch", "followed_id": chSmall, "follower_id": fmt.Sprintf("sm-%d", i),
			"status": "active", "followed_at": at, "last_event_at": at,
		})
	}
	if _, err := s.DB.Collection("follow_relationship_ledgers").InsertMany(ctx, smallLedgers); err != nil {
		return err
	}
	// Seed both due channels: chSparse older than chSmall.
	if err := s.Redis.ZAdd(ctx, dueKey,
		redis.Z{Score: float64(nowMs - 10_000), Member: chSparse},
		redis.Z{Score: float64(nowMs - 5_000), Member: chSmall},
	).Err(); err != nil {
		return err
	}

	// Pass 1 must process ONLY chSparse (bounded 1 channel per pass).
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once bounded pass 1: %w", err)
	}
	sparse, err := defenseReadBaseline(ctx, s, chSparse)
	if err != nil {
		return err
	}
	if sparse.SampleDays != 6 || sparse.StreamCount != 6 || sparse.AttackThreshold != nil {
		return fmt.Errorf("sparse channel must yield null attackThreshold, got %+v", sparse)
	}
	if err := d.absentKeys("follow:defense:baseline:" + chSmall); err != nil {
		return fmt.Errorf("bounded pass processed more than one channel: %w", err)
	}

	// Pass 2 drains chSmall with floor=500.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once bounded pass 2: %w", err)
	}
	small, err := defenseReadBaseline(ctx, s, chSmall)
	if err != nil {
		return err
	}
	if small.SampleDays != 7 || small.StreamCount != 3 || small.AttackThreshold == nil || !defenseNear(*small.AttackThreshold, 500, 1e-6) {
		return fmt.Errorf("small channel floor mismatch: %+v", small)
	}

	// Pass 3 replay with nothing due: idempotent no-op.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once idle replay: %w", err)
	}

	// 4. Failure and recovery: wrong-type due key must fail --once with non-zero exit code, then recover once cleared.
	if err := s.Redis.Del(ctx, dueKey).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, dueKey, "corrupt-not-zset", time.Minute).Err(); err != nil {
		return err
	}
	_, execErr := s.Exec(ctx, nil, "--once")
	var exitErr *exec.ExitError
	if !errors.As(execErr, &exitErr) || exitErr.ExitCode() == 0 {
		return fmt.Errorf("expected non-zero exit on corrupt due key, got %v", execErr)
	}
	if err := s.Redis.Del(ctx, dueKey).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, dueKey, redis.Z{Score: float64(nowMs - 1_000), Member: chSmall}).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("recovery after corrupt due key: %w", err)
	}
	recovered, err := defenseReadBaseline(ctx, s, chSmall)
	if err != nil {
		return err
	}
	if recovered.AttackThreshold == nil || !defenseNear(*recovered.AttackThreshold, 500, 1e-6) {
		return fmt.Errorf("recovered baseline mismatch: %+v", recovered)
	}
	return nil
}
