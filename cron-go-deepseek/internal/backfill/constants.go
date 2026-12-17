package backfill

import "time"

// Worker-specific Redis keys, leases and pacing. Shared AI usage keys,
// collections, scripts and payload rules live in internal/usage.
const (
	WorkerLabel = "ai_usage_backfill"

	ConsumerKey       = "worker:ai-usage-backfill:consumer"
	ConsumerTTL       = 120 * time.Second
	ConsumerHeartbeat = 30 * time.Second
	ConsumerRetry     = 1 * time.Second
	SweepKey          = "worker:ai-usage-backfill:daily-sweep"

	CleanupTimeout = 5 * time.Second
)

// ReclaimProcessingLua moves interrupted processing entries back to the queue
// before a consumer starts draining, matching RECLAIM_SCRIPT.
const ReclaimProcessingLua = `
local moved = 0
while true do
  local item = redis.call('LPOP', KEYS[1])
  if not item then return moved end
  redis.call('LPUSH', KEYS[2], item)
  moved = moved + 1
end
`

// ReleaseLockLua removes a lease only when the caller still owns it.
const ReleaseLockLua = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0
`

// ExtendConsumerLua is the consumer heartbeat renewal script. Its TTL is the
// fixed 120 seconds used by the baseline worker.
const ExtendConsumerLua = `if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], 120) end return 0`
