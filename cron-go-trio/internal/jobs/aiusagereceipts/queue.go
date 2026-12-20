package aiusagereceipts

import (
	"context"
	"errors"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/usage"
)

const queueChunk = 200

var errQueueLeaseLost = errors.New("AI usage receipt queue lease lost")

// The processing list is already in claim order. Its prefix belongs to the
// new owner after a crash. Fill only the remaining slots from the ready queue.
// An empty array means idle. A nil reply means busy on acquisition and
// lease loss on continuation. Neither case mutates the queue.
const claimScript = `
local n = tonumber(ARGV[3])
if ARGV[4] == '1' then
    if redis.call('LLEN', KEYS[2]) == 0 and redis.call('LLEN', KEYS[3]) == 0 then return {} end
    if not redis.call('SET', KEYS[1], ARGV[1], 'NX', 'EX', ARGV[2]) then return false end
elseif redis.call('GET', KEYS[1]) ~= ARGV[1] then
    return false
end
local items = redis.call('LRANGE', KEYS[3], 0, n-1)
local existing = #items
for i = existing+1, n do
    local item = redis.call('LMOVE', KEYS[2], KEYS[3], 'LEFT', 'RIGHT')
    if not item then break end
    items[i] = item
end
-- Reclaiming a stalled or contended prefix must not restart its age.
if existing > 0 then
    redis.call('HSETNX', KEYS[4], 'processingSince', ARGV[5])
elseif #items > 0 then
    redis.call('HSET', KEYS[4], 'processingSince', ARGV[5])
end
return items`

var (
	claimBatch  = redis.NewScript(claimScript)
	settleBatch = redis.NewScript(settleScript)
)

// Use EVALSHA after the first request. The script retries with its source
// if Valkey has restarted or evicted the script.
func (w *worker) eval(ctx context.Context, script *redis.Script, src string, keys []string, args ...any) *redis.Cmd {
	if client, ok := w.cache.(redis.Scripter); ok {
		return script.Run(ctx, client, keys, args...)
	}
	return w.cache.Eval(ctx, src, keys, args...)
}

func (w *worker) claim(ctx context.Context, owner string, limit int, acquire bool) ([]string, error) {
	return unit(w, ctx, func(ctx context.Context) ([]string, error) {
		q := usage.ReceiptsQueue
		keys := []string{w.cfg.lockKey, q.Queue, q.Processing, q.HealthKey()}
		raws, err := w.eval(ctx, claimBatch, claimScript, keys, owner, usage.JSString(w.cfg.lockTTLSeconds), limit, acquire, w.env.Clock.Now().UnixMilli()).StringSlice()
		if errors.Is(err, redis.Nil) {
			if acquire {
				return nil, nil
			}
			return nil, errQueueLeaseLost
		}
		return raws, err
	})
}

// Settle one claimed prefix in FIFO order. Each pair of arguments carries
// the exact raw value and its attempt limit (0 = ack, -1 = leave for reclaim).
// Verify the entire prefix before changing any counter. A stale owner or a
// mismatched claim gets no credit, retries or dead letters. On storage errors
// the source entry stays recoverable until its destination write succeeds.
const settleScript = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return false end
local n = (#ARGV-2)/2
local release = ARGV[#ARGV] == '1'
local items = redis.call('LRANGE', KEYS[2], 0, n-1)
local decisions = {}
local sameChannel = n > 1
for i = 1, n do
    if items[i] ~= ARGV[2*i] then return false end
    if ARGV[2*i+1] ~= '0' or KEYS[5+2*i] ~= KEYS[7] then sameChannel = false end
end
-- A clean single-channel burst can retire its whole prefix at once.
if sameChannel then
    local retries = {}
    for i = 1, n do
        retries[i] = KEYS[4+2*i]
        decisions[i] = 0
    end
    redis.call('INCRBY', KEYS[7], n)
    redis.call('DEL', unpack(retries))
    redis.call('LTRIM', KEYS[2], n, -1)
    if release then redis.call('DEL', KEYS[1]) end
    return decisions
end
for i = 1, n do
    local raw = items[i]
    local limit = tonumber(ARGV[2*i+1])
    local retry = KEYS[4+2*i]
    if limit < 0 then
        decisions[i] = -1
    elseif limit == 0 then
        redis.call('INCR', KEYS[5+2*i])
        redis.call('DEL', retry)
        decisions[i] = 0
    else
        local attempts = redis.call('INCR', retry)
        redis.call('EXPIRE', retry, 604800)
        redis.call('HINCRBY', KEYS[5], 'failures', 1)
        if attempts >= limit then
            redis.call('RPUSH', KEYS[4], raw)
            redis.call('DEL', retry)
            decisions[i] = 2
        else
            redis.call('RPUSH', KEYS[3], raw)
            decisions[i] = 1
        end
    end
    if limit >= 0 then redis.call('LREM', KEYS[2], 1, raw) end
end
if release then redis.call('DEL', KEYS[1]) end
return decisions`

func (w *worker) settle(ctx context.Context, owner string, items []item, release bool) ([]int64, error) {
	q := usage.ReceiptsQueue
	keys := make([]string, 5, 5+2*len(items))
	keys[0], keys[1], keys[2], keys[3], keys[4] = w.cfg.lockKey, q.Processing, q.Queue, q.Dead, q.HealthKey()
	args := make([]any, 1, 2+2*len(items))
	args[0] = owner
	for i := range items {
		it := &items[i]
		limit := 0
		switch {
		// Contention belongs to the customer, not to the receipt. Leave the
		// claimed prefix in place and retry on the next normally paced pass.
		case it.finish == nil || errors.Is(it.out.Err, usage.ErrLedgerBusy) || errors.Is(it.out.Err, usage.ErrLeaseLost):
			limit = -1
		case it.invalid:
			limit = 1
		case it.out.Err != nil:
			limit = maxAttempts
		}
		keys = append(keys, q.RetryKey(it.raw), usage.GenerationKey(it.channel))
		args = append(args, it.raw, limit)
	}
	args = append(args, release)
	return unit(w, ctx, func(ctx context.Context) ([]int64, error) {
		decisions, err := w.eval(ctx, settleBatch, settleScript, keys, args...).Int64Slice()
		if errors.Is(err, redis.Nil) {
			return nil, errQueueLeaseLost
		}
		if err == nil && len(decisions) != len(items) {
			return nil, errors.New("invalid receipt settlement response")
		}
		return decisions, err
	})
}

const renewScript = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], ARGV[2]) end
return 0`

func (w *worker) renew(ctx context.Context, owner string, cancel context.CancelCauseFunc) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.env.Clock.After(w.cfg.heartbeat()):
			n, err := unit(w, ctx, func(ctx context.Context) (int64, error) {
				return w.cache.Eval(ctx, renewScript, []string{w.cfg.lockKey}, owner, usage.JSString(w.cfg.lockTTLSeconds)).Int64()
			})
			if errors.Is(err, errUnitTimeout) {
				cancel(err)
				return
			}
			if ctx.Err() != nil {
				return
			}
			if err != nil || n != 1 {
				cancel(errQueueLeaseLost)
				return
			}
		}
	}
}
