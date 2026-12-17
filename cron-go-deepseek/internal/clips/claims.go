package clips

// Exact clip claim Lua scripts from clip_recommendation_claims.ts. KEYS start
// with the worker lock and processing list; ARGV start with owner and raw claim.
const (
	ClipClaimAcknowledgeLua = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
local removed = redis.call('LREM', KEYS[2], 1, ARGV[2])
if removed > 0 and #KEYS > 2 then redis.call('DEL', KEYS[3]) end
return removed
`
	ClipClaimRequeueLua = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
if not redis.call('LPOS', KEYS[2], ARGV[2]) then return 0 end
local pushed = redis.pcall('LPUSH', KEYS[3], ARGV[3])
if type(pushed) == 'table' and pushed.err then return redis.error_reply(pushed.err) end
return redis.call('LREM', KEYS[2], 1, ARGV[2])
`
	ClipClaimDeadLetterLua = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
if not redis.call('LPOS', KEYS[2], ARGV[2]) then return 0 end
local pushed = redis.pcall('RPUSH', KEYS[3], ARGV[3])
if type(pushed) == 'table' and pushed.err then return redis.error_reply(pushed.err) end
redis.call('LREM', KEYS[2], 1, ARGV[2])
if #KEYS > 3 then redis.call('DEL', KEYS[4]) end
return 1
`
	ClipClaimRecoverLua = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end
return redis.call('RPOPLPUSH', KEYS[2], KEYS[3])
`
)

// Worker lock scripts from the legacy worker. They are exposed for parity
// inspection; the production adapter uses the shared Redis lease helpers.
const (
	ClipWorkerReleaseLockLua = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('DEL', KEYS[1])
end
return 0
`
	ClipWorkerExtendLockLua = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('EXPIRE', KEYS[1], ARGV[2])
end
return 0
`
)
