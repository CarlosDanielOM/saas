local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
local raw = redis.call('GET', KEYS[1])
if not raw then redis.call('ZREM', KEYS[3], ARGV[1]); return {0, ''} end
if redis.call('GET', KEYS[4]) then return {0, ''} end
local summary = cjson.decode(raw)
local current = redis.call('GET', KEYS[2])
local state = current and cjson.decode(current)
if state and state.mode ~= 'normal' then
    summary.notBefore = math.max(summary.notBefore, state.expiresAt)
    summary.attack = summary.attack or state.mode == 'attack'
end
if summary.notBefore > now then
    redis.call('SET', KEYS[1], cjson.encode(summary), 'EX', ARGV[3])
    redis.call('ZADD', KEYS[3], summary.notBefore, ARGV[1])
    return {0, ''}
end
redis.call('SET', KEYS[4], ARGV[2], 'EX', 120)
redis.call('SET', KEYS[1], cjson.encode(summary), 'EX', ARGV[3])
return {1, cjson.encode(summary)}
