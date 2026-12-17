package queue

// EnqueueDeduplicatedJobLua is the exact ENQUEUE_DEDUPLICATED_JOB script.
const EnqueueDeduplicatedJobLua = `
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
`

// PublishDurableCronJobLua is the exact PUBLISH_DURABLE_CRON_JOB script.
const PublishDurableCronJobLua = `
local found = redis.call('LPOS', KEYS[1], ARGV[1], 'MAXLEN', ARGV[2])
if not found then redis.call('LPUSH', KEYS[1], ARGV[1]) end
if KEYS[2] then redis.call('SET', KEYS[2], '1') end
if found then return 0 else return 1 end
`
