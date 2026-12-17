package ast

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"

	"github.com/redis/go-redis/v9"
)

// Timer queue keys and limits (shared with the TS bot; keep exact).
const (
	TimerIndexKey      = "ast:timers:pending"
	TimerJobPrefix     = "ast:timers:job:"
	TimerChannelPrefix = "ast:timers:channel:"
	MaxChannelTimers   = 100
	MaxPendingTimers   = 10000
	MaxTimerJobBytes   = 64 * 1024
	TimerJobVersion    = 1
)

// TimerJob is the cached job envelope (JSON version 1).
type TimerJob struct {
	Version   int          `json:"version"`
	ID        string       `json:"id"`
	DueAt     int64        `json:"dueAt"`
	ExpiresAt int64        `json:"expiresAt"`
	Body      *Node        `json:"body"`
	Context   TimerContext `json:"context"`
}

// Store the job and both indexes together; index scores let stale entries
// be pruned even if the payload already expired.
const enqueueScript = `
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', ARGV[5] - ARGV[6])
redis.call('ZREMRANGEBYSCORE', KEYS[3], '-inf', ARGV[5])
if redis.call('ZCARD', KEYS[2]) >= tonumber(ARGV[7]) or redis.call('ZCARD', KEYS[3]) >= tonumber(ARGV[8]) then return 0 end
redis.call('SET', KEYS[1], ARGV[1], 'PXAT', ARGV[4])
redis.call('ZADD', KEYS[2], ARGV[3], ARGV[2])
redis.call('ZADD', KEYS[3], ARGV[4], ARGV[2])
redis.call('PEXPIREAT', KEYS[3], redis.call('ZRANGE', KEYS[3], -1, -1, 'WITHSCORES')[2])
return 1`

// Consume before executing: at most once across instances.
const claimScript = `
local raw = redis.call('GET', KEYS[1])
if not raw then redis.call('ZREM', KEYS[2], ARGV[1]); return nil end
local job = cjson.decode(raw)
if job.dueAt > tonumber(ARGV[2]) then return nil end
redis.call('DEL', KEYS[1])
redis.call('ZREM', KEYS[2], ARGV[1])
redis.call('ZREM', KEYS[3], ARGV[1])
if job.expiresAt <= tonumber(ARGV[2]) then return nil end
return raw`

// TimerRedis is the client surface the queue uses (*redis.Client fits).
type TimerRedis interface {
	Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd
	Get(ctx context.Context, key string) *redis.StringCmd
	ZRem(ctx context.Context, key string, members ...interface{}) *redis.IntCmd
	ZRemRangeByScore(ctx context.Context, key, min, max string) *redis.IntCmd
	ZRangeWithScores(ctx context.Context, key string, start, stop int64) *redis.ZSliceCmd
}

// TimerQueue is the Redis timer store. It implements TimerScheduler.
type TimerQueue struct {
	client func(ctx context.Context) (TimerRedis, error)
	clock  core.Clock
	newID  func() string
}

// NewTimerQueue uses the process Redis provider, fetched per call.
func NewTimerQueue(r core.Redis, clock core.Clock) *TimerQueue {
	return &TimerQueue{
		client: func(ctx context.Context) (TimerRedis, error) {
			if r == nil {
				return nil, errors.New("ast: no redis provider")
			}
			c, err := r.Client(ctx, "AstTimer")
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		clock: clock,
		newID: NewUUID,
	}
}

// NewTimerQueueWith uses an explicit client (tests, alternative wiring).
func NewTimerQueueWith(client TimerRedis, clock core.Clock, newID func() string) *TimerQueue {
	if newID == nil {
		newID = NewUUID
	}
	return &TimerQueue{client: func(context.Context) (TimerRedis, error) { return client, nil }, clock: clock, newID: newID}
}

// NewUUID returns a random RFC 4122 version 4 UUID.
func NewUUID() string { return doc.NewUUID() }

func (q *TimerQueue) nowMs() int64 {
	if q.clock != nil {
		return q.clock.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// NewTimerJob builds the job envelope for a body due in seconds.
func NewTimerJob(id string, nowMs int64, seconds float64, body *Node, ec *ExecutionContext) TimerJob {
	delay := int64(jsRound(seconds * 1000))
	return TimerJob{
		Version: TimerJobVersion, ID: id, DueAt: nowMs + delay,
		ExpiresAt: nowMs + delay + TimerGrace.Milliseconds(),
		Body:      body, Context: SnapshotTimerContext(ec),
	}
}

// EncodeTimerJob encodes a job and enforces the 64 KiB limit.
func EncodeTimerJob(job TimerJob) (string, error) {
	raw, err := marshalNoEscape(job)
	if err != nil {
		return "", err
	}
	if len(raw) > MaxTimerJobBytes {
		return "", ErrTimerTooLarge
	}
	return string(raw), nil
}

// DecodeTimerJob decodes and version-checks a job.
func DecodeTimerJob(raw string) (TimerJob, error) {
	var job TimerJob
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return TimerJob{}, err
	}
	if job.Version != TimerJobVersion {
		return TimerJob{}, ErrTimerVersion
	}
	if job.Body == nil {
		job.Body = Root()
	}
	return job, nil
}

// ScheduleTimer enqueues a body; ErrTimerLimit when a limit is reached.
func (q *TimerQueue) ScheduleTimer(ctx context.Context, seconds float64, body *Node, ec *ExecutionContext) error {
	_, err := q.Enqueue(ctx, seconds, body, ec)
	return err
}

// Enqueue stores a job atomically with its indexes and returns it.
func (q *TimerQueue) Enqueue(ctx context.Context, seconds float64, body *Node, ec *ExecutionContext) (TimerJob, error) {
	now := q.nowMs()
	job := NewTimerJob(q.newID(), now, seconds, body, ec)
	payload, err := EncodeTimerJob(job)
	if err != nil {
		return TimerJob{}, err
	}
	client, err := q.client(ctx)
	if err != nil {
		return TimerJob{}, err
	}
	keys := []string{TimerJobPrefix + job.ID, TimerIndexKey, TimerChannelPrefix + ec.BroadcasterID}
	args := []interface{}{payload, job.ID, strconv.FormatInt(job.DueAt, 10), strconv.FormatInt(job.ExpiresAt, 10),
		strconv.FormatInt(now, 10), strconv.FormatInt(TimerGrace.Milliseconds(), 10),
		strconv.Itoa(MaxPendingTimers), strconv.Itoa(MaxChannelTimers)}
	accepted, err := client.Eval(ctx, enqueueScript, keys, args...).Int64()
	if err != nil {
		return TimerJob{}, err
	}
	if accepted != 1 {
		return TimerJob{}, ErrTimerLimit
	}
	return job, nil
}

// PendingTimer is an indexed job id and its due time (ms).
type PendingTimer struct {
	ID    string
	DueAt int64
}

// Pending prunes entries past the grace period and lists pending jobs.
func (q *TimerQueue) Pending(ctx context.Context) ([]PendingTimer, error) {
	client, err := q.client(ctx)
	if err != nil {
		return nil, err
	}
	cutoff := strconv.FormatInt(q.nowMs()-TimerGrace.Milliseconds(), 10)
	if err := client.ZRemRangeByScore(ctx, TimerIndexKey, "-inf", cutoff).Err(); err != nil {
		return nil, err
	}
	entries, err := client.ZRangeWithScores(ctx, TimerIndexKey, 0, MaxPendingTimers-1).Result()
	if err != nil {
		return nil, err
	}
	out := make([]PendingTimer, 0, len(entries))
	for _, z := range entries {
		id, _ := z.Member.(string)
		out = append(out, PendingTimer{ID: id, DueAt: int64(z.Score)})
	}
	return out, nil
}

// Claim atomically takes a due job. ok is false when the job is gone, not
// yet due, expired or claimed elsewhere. A claimed job is never retried.
func (q *TimerQueue) Claim(ctx context.Context, id string) (TimerJob, bool, error) {
	client, err := q.client(ctx)
	if err != nil {
		return TimerJob{}, false, err
	}
	pending, err := client.Get(ctx, TimerJobPrefix+id).Result()
	if errors.Is(err, redis.Nil) {
		return TimerJob{}, false, client.ZRem(ctx, TimerIndexKey, id).Err()
	}
	if err != nil {
		return TimerJob{}, false, err
	}
	var envelope struct {
		Context struct {
			BroadcasterID string `json:"broadcasterId"`
		} `json:"context"`
	}
	if err := json.Unmarshal([]byte(pending), &envelope); err != nil {
		return TimerJob{}, false, err
	}
	keys := []string{TimerJobPrefix + id, TimerIndexKey, TimerChannelPrefix + envelope.Context.BroadcasterID}
	raw, err := client.Eval(ctx, claimScript, keys, id, strconv.FormatInt(q.nowMs(), 10)).Result()
	if errors.Is(err, redis.Nil) {
		return TimerJob{}, false, nil
	}
	if err != nil {
		return TimerJob{}, false, err
	}
	text, ok := raw.(string)
	if !ok {
		return TimerJob{}, false, nil
	}
	job, err := DecodeTimerJob(text)
	if err != nil {
		return TimerJob{}, false, err
	}
	return job, true, nil
}

// TimerBase builds the fresh channel context a due job runs on (the
// composition supplies the current plan, stores and save hooks).
type TimerBase func(ctx context.Context, sc SpecialContext) (*ExecutionContext, error)

// TimerBaseRequest is the SpecialContext the bot builds for a due job.
func TimerBaseRequest(saved TimerContext) SpecialContext {
	eventData := make(map[string]any, len(saved.EventData)+3)
	for k, v := range saved.EventData {
		eventData[k] = v
	}
	eventData["chatter_user_id"] = saved.UserID
	eventData["chatter_user_login"] = saved.UserLogin
	eventData["chatter_user_name"] = saved.UserDisplayName
	level := int(saved.UserLevel)
	sc := SpecialContext{
		ChannelID: saved.BroadcasterID, ScopeType: saved.ScopeType, ScopeName: saved.ScopeName,
		ScopeAliases: nonNil(saved.ScopeAliases), EventData: eventData, EventsubData: saved.EventsubData,
		UserLevel: &level, Count: saved.Count, ExtraContext: saved.ExtraContext,
	}
	if saved.Argument != nil {
		sc.Argument = *saved.Argument
	}
	return sc
}

// ExecuteTimerJob evaluates a claimed job and delivers its message and
// references. A failed send is returned as an error.
func ExecuteTimerJob(ctx context.Context, eng *Engine, job TimerJob, base TimerBase, d *Delivery) error {
	saved := job.Context
	b, err := base(ctx, TimerBaseRequest(saved))
	if err != nil {
		return err
	}
	ec := RestoreTimerContext(b, saved)
	res, err := eng.Evaluate(ctx, job.Body, ec)
	if err != nil {
		return err
	}
	sent, err := d.Deliver(ctx, saved.BroadcasterID, &DeliveryMessage{
		ParsedText: Text(res.Value), References: res.Context.Run.TakeReferences()}, true)
	if err != nil {
		return err
	}
	if sent.Error {
		if msg := strings.TrimSpace(sent.Message); msg != "" {
			return errors.New(msg)
		}
		return errors.New("AST timer delivery failed")
	}
	return nil
}
