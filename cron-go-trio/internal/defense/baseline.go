package defense

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const baselinePrefix = "follow:defense:baseline:"
const due = baselinePrefix + "due"
const day = 24 * time.Hour

func calculateBaseline(days, streams, attacks []M, now time.Time) M {
	blocked := map[string]bool{}
	samples := map[string]bool{}
	for _, a := range attacks {
		if d := str(a["_id"]); d < now.UTC().Format(time.DateOnly) {
			blocked[d] = true
		}
	}
	var daily, streamed, count float64
	for _, d := range days {
		id := str(d["_id"])
		if !blocked[id] {
			samples[id] = true
			daily += num(d["follows"])
		}
	}
	for _, d := range streams {
		id := str(d["_id"])
		if !blocked[id] {
			samples[id] = true
			streamed += num(d["follows"])
			count += num(d["count"])
		}
	}
	averageDaily := max(daily, streamed) / float64(max(1, 30-len(blocked)))
	var averageStream float64
	if count > 0 {
		averageStream = streamed / count
	}
	var threshold any
	if len(samples) >= 7 && count >= 3 {
		threshold = math.Ceil(max(500, 2*averageDaily, 2*averageStream))
	}
	return M{"calculatedAt": now.UnixMilli(), "averageDaily": averageDaily, "averageStream": averageStream,
		"sampleDays": len(samples), "streamCount": count, "excludedDays": len(blocked), "attackThreshold": threshold}
}

// An absent or old baseline disables automatic attack until enough clean
// history exists. Use LT to bring the next refresh forward, never postpone it.
func (s *service) baselineThreshold(ctx context.Context, channel string) (float64, error) {
	k := baselinePrefix + channel
	value, err := cached(ctx, s.cache, k)
	if err != nil {
		return 0, err
	}
	calculated, ok := value["calculatedAt"].(float64)
	if !ok || s.ms()-int64(calculated) > day.Milliseconds() {
		requested, err := s.cache.SetNX(ctx, k+":requested", "1", time.Minute).Result()
		if err != nil {
			return 0, err
		}
		if requested {
			err = s.cache.ZAddArgs(ctx, due, redis.ZAddArgs{LT: true, Members: []redis.Z{{Member: channel, Score: float64(s.ms())}}}).Err()
			if err != nil {
				return 0, err
			}
		}
	}
	if !ok || s.ms()-int64(calculated) > 2*day.Milliseconds() || value["attackThreshold"] == nil {
		return math.Inf(1), nil
	}
	return num(value["attackThreshold"]), nil
}

func timed(clock core.Clock, phases core.Phases, name string, work func() error) error {
	start := clock.Now()
	defer func() { phases[name] = float64(clock.Now().Sub(start)) / float64(time.Millisecond) }()
	return work()
}

func (s *service) refreshBaseline(ctx context.Context, channel string, now time.Time, phases core.Phases) error {
	end := now.UTC().Truncate(day)
	start := end.Add(-30 * day)
	period := M{"$gte": start, "$lt": end}
	queries := []struct {
		name, phase, field string
		filter, group      M
	}{
		{"follow_relationship_ledgers", "ledgerMs", "$followed_at", M{"followed_id": channel, "followed_at": period}, M{"follows": M{"$sum": 1}}},
		{"streamsessions", "streamsMs", "$started_at", M{"channelID": channel, "status": "offline", "started_at": period, "ended_at": M{"$lte": end, "$ne": nil}, "duration_minutes": M{"$gt": 0}}, M{"follows": M{"$sum": "$follows"}, "count": M{"$sum": 1}}},
		{logs, "attacksMs", "$createdAt", M{"targetChannelID": channel, "modeTriggered": "attack", "createdAt": M{"$gte": start, "$lt": now}}, M{}},
	}
	var wg sync.WaitGroup
	var data [3][]M
	var elapsed [3]float64
	var failures [3]error
	for i, q := range queries {
		wg.Go(func() {
			began := s.env.Clock.Now()
			defer func() { elapsed[i] = float64(s.env.Clock.Now().Sub(began)) / float64(time.Millisecond) }()
			query, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			q.group["_id"] = M{"$dateToString": M{"format": "%Y-%m-%d", "date": q.field, "timezone": "UTC"}}
			data[i], failures[i] = s.aggregate(query, q.name, mongo.Pipeline{bson.D{{Key: "$match", Value: q.filter}}, bson.D{{Key: "$group", Value: q.group}}})
		})
	}
	wg.Wait()
	for i, q := range queries {
		phases[q.phase] = elapsed[i]
	}
	if err := errors.Join(failures[:]...); err != nil {
		return err
	}
	baseline := calculateBaseline(data[0], data[1], data[2], now)
	return timed(s.env.Clock, phases, "publishMs", func() error { return s.put(ctx, baselinePrefix+channel, baseline, 7*day) })
}

func (s *service) processBaseline(ctx context.Context, phases core.Phases) (int, error) {
	var next []redis.Z
	err := timed(s.env.Clock, phases, "queueMs", func() error {
		if err := s.connectCache(ctx); err != nil {
			return err
		}
		var err error
		next, err = s.cache.ZRangeWithScores(ctx, due, 0, 0).Result()
		return err
	})
	if err != nil || len(next) == 0 || next[0].Score > float64(s.ms()) {
		return 0, err
	}
	finish := core.BeginWorkerItem(s.env, time.UnixMilli(int64(next[0].Score)))
	defer func() { finish(err) }()
	channel := str(next[0].Member)
	schedule := func(phase string, d time.Duration) error {
		return timed(s.env.Clock, phases, phase, func() error {
			return s.cache.ZAdd(ctx, due, redis.Z{Member: channel, Score: float64(s.now().Add(d).UnixMilli())}).Err()
		})
	}
	if err = schedule("claimMs", time.Minute); err != nil {
		return 0, err
	}
	if err = s.refreshBaseline(ctx, channel, s.now(), phases); err != nil {
		core.WorkerRetry(s.env)
		return 0, err
	}
	if err = schedule("rescheduleMs", time.Hour); err != nil {
		return 0, err
	}
	return 1, nil
}

const backlogScript = `
local count = redis.call('ZCOUNT', KEYS[1], '-inf', ARGV[1])
if count == 0 then return {0, ''} end
local first = redis.call('ZRANGE', KEYS[1], 0, 0, 'WITHSCORES')
return {count, first[2]}
`

func (s *service) backlog(ctx context.Context) (core.Health, error) {
	now := s.ms()
	c, err := s.env.Redis.Client(ctx, "defenseBaseline.health")
	if err != nil {
		return nil, err
	}
	result, err := c.Eval(ctx, backlogScript, []string{due}, now).Slice()
	if err != nil {
		return nil, err
	}
	if len(result) != 2 {
		return nil, errors.New("Invalid baseline health result")
	}
	count := integer(result[0])
	var age any
	if count > 0 {
		score, err := strconv.ParseFloat(str(result[1]), 64)
		if err != nil || math.IsNaN(score) || math.IsInf(score, 0) || score > float64(now) {
			return nil, errors.New("Invalid baseline health score")
		}
		age = float64(now) - score
	}
	return core.Health{"backlog_channels": count, "oldest_due_age_ms": age}, nil
}

func BaselineRuntime(ctx context.Context, env *core.Env) (core.Runtime, error) {
	s, err := open(ctx, env, "follow-defense-baseline")
	if err != nil {
		return core.Runtime{}, err
	}
	fmt.Fprintln(env.Stdout, "Follow defense baseline worker ready")
	return core.Runtime{Pass: func(ctx context.Context) (core.Outcome, error) {
		phases := core.Phases{}
		n, err := s.processBaseline(ctx, phases)
		if err != nil {
			env.Log.Error("Follow defense baseline refresh failed", core.Fields{"errorCode": fmt.Sprintf("%T", err)})
		}
		return core.Outcome{Events: n, Phases: phases, Failed: err != nil}, nil
	}, Delay: core.BurstBackoff(8), Health: s.backlog}, nil
}
