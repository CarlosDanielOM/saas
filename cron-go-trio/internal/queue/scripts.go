package queue

// Script is one server-side Lua operation. Name identifies it to fakes and
// logs; Source is sent with EVALSHA, falling back to EVAL.
type Script struct {
	Name   string
	Source string
}

// EnqueueDeduplicated is ENQUEUE_DEDUPLICATED_JOB: one atomic step so a
// dedupe marker never acknowledges an unpushed job.
// KEYS: dedupe, queue[, acceptance]. ARGV: ttl seconds, payload.
var EnqueueDeduplicated = &Script{Name: "enqueue-deduplicated", Source: `
if KEYS[3] and redis.call('EXISTS', KEYS[3]) == 1 then return 0 end
if not redis.call('SET', KEYS[1], '1', 'NX', 'EX', ARGV[1]) then return 0 end
if KEYS[3] then
    local accepted = redis.pcall('SET', KEYS[3], '1')
    if type(accepted) == 'table' and accepted.err then
        redis.call('DEL', KEYS[1])
        return redis.error_reply(accepted.err)
    end
end
local pushed = redis.pcall('LPUSH', KEYS[2], ARGV[2])
if type(pushed) == 'table' and pushed.err then
    redis.call('DEL', KEYS[1])
    if KEYS[3] then redis.call('DEL', KEYS[3]) end
    return redis.error_reply(pushed.err)
end
return 1
`}

// PublishDurable is PUBLISH_DURABLE_CRON_JOB: push the payload unless it is
// already within the first ARGV[2] entries, and set the acceptance marker.
// The bounded search can allow duplicates deep in a backlog; the Mongo
// claim fences them. KEYS: queue[, marker]. ARGV: payload, scan limit.
var PublishDurable = &Script{Name: "publish-durable", Source: `
local found = redis.call('LPOS', KEYS[1], ARGV[1], 'MAXLEN', ARGV[2])
if not found then redis.call('LPUSH', KEYS[1], ARGV[1]) end
if KEYS[2] then redis.call('SET', KEYS[2], '1') end
if found then return 0 else return 1 end
`}

// Fenced processing-list scripts (CLIP_CLAIM_SCRIPTS). KEYS start with the
// worker lock and processing list; ARGV start with the owner and raw claim.
// Each returns -1 when the caller no longer owns the lock.
var (
	// KEYS: lock, processing[, extraDel]. ARGV: owner, raw. Returns LREM count.
	AcknowledgeClaim = &Script{Name: "acknowledge-claim", Source: `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
local removed = redis.call('LREM', KEYS[2], 1, ARGV[2])
if removed > 0 and #KEYS > 2 then redis.call('DEL', KEYS[3]) end
return removed
`}
	// KEYS: lock, processing, queue. ARGV: owner, raw, replacement.
	// Returns the LREM count, 0 when raw is not in processing.
	RequeueClaim = &Script{Name: "requeue-claim", Source: `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
if not redis.call('LPOS', KEYS[2], ARGV[2]) then return 0 end
local pushed = redis.pcall('LPUSH', KEYS[3], ARGV[3])
if type(pushed) == 'table' and pushed.err then return redis.error_reply(pushed.err) end
return redis.call('LREM', KEYS[2], 1, ARGV[2])
`}
	// KEYS: lock, processing, deadLetter[, extraDel]. ARGV: owner, raw, payload.
	DeadLetterClaim = &Script{Name: "dead-letter-claim", Source: `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
if not redis.call('LPOS', KEYS[2], ARGV[2]) then return 0 end
local pushed = redis.pcall('RPUSH', KEYS[3], ARGV[3])
if type(pushed) == 'table' and pushed.err then return redis.error_reply(pushed.err) end
redis.call('LREM', KEYS[2], 1, ARGV[2])
if #KEYS > 3 then redis.call('DEL', KEYS[4]) end
return 1
`}
	// KEYS: lock, processing, queue. ARGV: owner. Returns the moved raw or nil.
	RecoverClaim = &Script{Name: "recover-claim", Source: `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
return redis.call('RPOPLPUSH', KEYS[2], KEYS[3])
`}
)

// Owner-checked lock scripts used by every worker lease.
var (
	// KEYS: lock. ARGV: owner, ttl seconds. 1 when extended.
	ExtendLock = &Script{Name: "extend-lock", Source: `
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('EXPIRE', KEYS[1], ARGV[2])
end
return 0
`}
	// KEYS: lock. ARGV: owner. 1 when deleted.
	ReleaseLock = &Script{Name: "release-lock", Source: `
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('DEL', KEYS[1])
end
return 0
`}
)
