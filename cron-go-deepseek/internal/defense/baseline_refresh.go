package defense

import (
	"context"
	"errors"
	"math"
	"strconv"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	baselineLedgerCollection = "follow_relationship_ledgers"
	baselineStreamCollection = "streamsessions"
	baselineAttackCollection = "follow_attack_logs"
	baselineQueryTimeout     = 10 * time.Second
	baselineCacheTTL         = 7 * 24 * time.Hour
)

func baselineFloorDiv(value, divisor int64) int64 {
	quotient := value / divisor
	if value%divisor != 0 && (value < 0) != (divisor < 0) {
		quotient--
	}
	return quotient
}

func baselineDateGroup(field string) bson.D {
	return bson.D{{Key: "$dateToString", Value: bson.D{
		{Key: "format", Value: "%Y-%m-%d"},
		{Key: "date", Value: field},
		{Key: "timezone", Value: "UTC"},
	}}}
}

func baselinePipelines(channelID string, now time.Time) (bson.A, bson.A, bson.A) {
	nowMs := now.UnixMilli()
	endMs := baselineFloorDiv(nowMs, BaselineDayMs) * BaselineDayMs
	end := time.UnixMilli(endMs).UTC()
	start := time.UnixMilli(endMs - BaselineSampleDays*BaselineDayMs).UTC()
	ledger := bson.A{
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "followed_id", Value: channelID},
			{Key: "followed_at", Value: bson.D{{Key: "$gte", Value: start}, {Key: "$lt", Value: end}}},
		}}},
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: baselineDateGroup("$followed_at")},
			{Key: "follows", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
	}
	streams := bson.A{
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "status", Value: "offline"},
			{Key: "started_at", Value: bson.D{{Key: "$gte", Value: start}, {Key: "$lt", Value: end}}},
			{Key: "ended_at", Value: bson.D{{Key: "$lte", Value: end}, {Key: "$ne", Value: nil}}},
			{Key: "duration_minutes", Value: bson.D{{Key: "$gt", Value: 0}}},
		}}},
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: baselineDateGroup("$started_at")},
			{Key: "follows", Value: bson.D{{Key: "$sum", Value: "$follows"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
	}
	attacks := bson.A{
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "targetChannelID", Value: channelID},
			{Key: "modeTriggered", Value: "attack"},
			{Key: "createdAt", Value: bson.D{{Key: "$gte", Value: start}, {Key: "$lt", Value: now.UTC()}}},
		}}},
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: baselineDateGroup("$createdAt")},
		}}},
	}
	return ledger, streams, attacks
}

func baselineAggregate(ctx context.Context, collection *mongo.Collection, pipeline bson.A) ([]bson.M, error) {
	queryCtx, cancel := context.WithTimeout(ctx, baselineQueryTimeout)
	defer cancel()
	cursor, err := collection.Aggregate(queryCtx, pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var rows []bson.M
	if err := cursor.All(queryCtx, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// RefreshDefenseBaseline ports refreshDefenseBaseline(channelID, now, phases):
// it aggregates the preceding 30 complete UTC days from the existing ledger,
// streamsessions and follow_attack_logs collections (read-only), excludes days
// with an attack-mode log, publishes the seven-day cache and records phase
// durations including failed phases.
func RefreshDefenseBaseline(ctx context.Context, db *mongo.Database, cache platform.Cache, channelID string, now time.Time, phases map[string]float64) (DefenseBaseline, error) {
	if db == nil {
		return DefenseBaseline{}, errors.New("defense baseline database is not configured")
	}
	ledgerPipeline, streamPipeline, attackPipeline := baselinePipelines(channelID, now)
	ledger := db.Collection(baselineLedgerCollection)
	streams := db.Collection(baselineStreamCollection)
	attacks := db.Collection(baselineAttackCollection)

	var (
		wg           sync.WaitGroup
		days         []BaselineDay
		streamRows   []BaselineStream
		attackDays   []string
		ledgerErr    error
		streamErr    error
		attackErr    error
		ledgerPhases = map[string]float64{}
		streamPhases = map[string]float64{}
		attackPhases = map[string]float64{}
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		rows, err := TimedPhase(ledgerPhases, "ledgerMs", func() ([]bson.M, error) {
			return baselineAggregate(ctx, ledger, ledgerPipeline)
		})
		if err != nil {
			ledgerErr = err
			return
		}
		days = make([]BaselineDay, 0, len(rows))
		for _, row := range rows {
			days = append(days, BaselineDay{Day: doc.String(row, "_id"), Follows: doc.Float(row, "follows")})
		}
	}()
	go func() {
		defer wg.Done()
		rows, err := TimedPhase(streamPhases, "streamsMs", func() ([]bson.M, error) {
			return baselineAggregate(ctx, streams, streamPipeline)
		})
		if err != nil {
			streamErr = err
			return
		}
		streamRows = make([]BaselineStream, 0, len(rows))
		for _, row := range rows {
			streamRows = append(streamRows, BaselineStream{
				Day: doc.String(row, "_id"), Follows: doc.Float(row, "follows"), Count: doc.Float(row, "count"),
			})
		}
	}()
	go func() {
		defer wg.Done()
		rows, err := TimedPhase(attackPhases, "attacksMs", func() ([]bson.M, error) {
			return baselineAggregate(ctx, attacks, attackPipeline)
		})
		if err != nil {
			attackErr = err
			return
		}
		endDay := time.UnixMilli(baselineFloorDiv(now.UnixMilli(), BaselineDayMs) * BaselineDayMs).UTC().Format("2006-01-02")
		attackDays = make([]string, 0, len(rows))
		for _, row := range rows {
			day := doc.String(row, "_id")
			if day != "" && day < endDay {
				attackDays = append(attackDays, day)
			}
		}
	}()
	wg.Wait()
	if phases != nil {
		for name, value := range ledgerPhases {
			phases[name] = value
		}
		for name, value := range streamPhases {
			phases[name] = value
		}
		for name, value := range attackPhases {
			phases[name] = value
		}
	}
	if ledgerErr != nil {
		return DefenseBaseline{}, ledgerErr
	}
	if streamErr != nil {
		return DefenseBaseline{}, streamErr
	}
	if attackErr != nil {
		return DefenseBaseline{}, attackErr
	}
	baseline := CalculateDefenseBaseline(days, streamRows, attackDays, now.UnixMilli())
	if _, err := TimedPhase(phases, "publishMs", func() (struct{}, error) {
		if cache == nil {
			return struct{}{}, errors.New("defense baseline cache is not configured")
		}
		client, err := cache.Client(ctx, baselineRefreshCaller)
		if err != nil {
			return struct{}{}, err
		}
		if client == nil {
			return struct{}{}, errors.New("defense baseline cache client is unavailable")
		}
		payload, err := encodeDefenseBaseline(baseline)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, client.Set(ctx, BaselineCacheKey(channelID), payload, baselineCacheTTL).Err()
	}); err != nil {
		return DefenseBaseline{}, err
	}
	return baseline, nil
}

// BacklogHealth is the bounded Redis-only baseline backlog probe result.
type BacklogHealth struct {
	DueChannels    int64
	OldestDueAgeMs *float64
}

const baselineBacklogScript = `
local count = redis.call('ZCOUNT', KEYS[1], '-inf', ARGV[1])
if count == 0 then return {0, ''} end
local first = redis.call('ZRANGE', KEYS[1], 0, 0, 'WITHSCORES')
return {count, first[2]}
`

// DefenseBaselineBacklog ports defenseBaselineBacklog(now): one Redis snapshot
// reports the due count and oldest due age, failing honestly on invalid scores.
func DefenseBaselineBacklog(ctx context.Context, cache platform.Cache, now time.Time) (BacklogHealth, error) {
	return DefenseBaselineBacklogWithCaller(ctx, cache, now, baselineHealthCaller)
}

func DefenseBaselineBacklogWithCaller(ctx context.Context, cache platform.Cache, now time.Time, caller string) (BacklogHealth, error) {
	if cache == nil {
		return BacklogHealth{}, errors.New("defense baseline cache is not configured")
	}
	client, err := cache.Client(ctx, caller)
	if err != nil {
		return BacklogHealth{}, err
	}
	if client == nil {
		return BacklogHealth{}, errors.New("defense baseline cache client is unavailable")
	}
	nowMs := now.UnixMilli()
	values, err := client.Eval(ctx, baselineBacklogScript, []string{BaselineDueKey}, strconv.FormatInt(nowMs, 10)).Slice()
	if err != nil {
		return BacklogHealth{}, err
	}
	if len(values) < 2 {
		return BacklogHealth{}, errors.New("Invalid baseline health score")
	}
	count, err := baselineInt64(values[0])
	if err != nil {
		return BacklogHealth{}, err
	}
	result := BacklogHealth{DueChannels: count}
	if count == 0 {
		return result, nil
	}
	oldest, ok := values[1].(string)
	if !ok {
		if raw, isBytes := values[1].([]byte); isBytes {
			oldest = string(raw)
		}
	}
	if oldest == "" {
		return BacklogHealth{}, errors.New("Invalid baseline health score")
	}
	score, err := strconv.ParseFloat(oldest, 64)
	if err != nil || math.IsNaN(score) || math.IsInf(score, 0) || score > float64(nowMs) {
		return BacklogHealth{}, errors.New("Invalid baseline health score")
	}
	age := float64(nowMs) - score
	result.OldestDueAgeMs = &age
	return result, nil
}

func baselineInt64(value any) (int64, error) {
	switch typed := value.(type) {
	case int64:
		return typed, nil
	case int:
		return int64(typed), nil
	case int32:
		return int64(typed), nil
	case uint64:
		return int64(typed), nil
	case float64:
		return int64(typed), nil
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		if err != nil {
			return 0, errors.New("Invalid baseline health score")
		}
		return parsed, nil
	case []byte:
		parsed, err := strconv.ParseInt(string(typed), 10, 64)
		if err != nil {
			return 0, errors.New("Invalid baseline health score")
		}
		return parsed, nil
	default:
		return 0, errors.New("Invalid baseline health score")
	}
}
