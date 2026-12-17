local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
if redis.call('GET', KEYS[3]) then return {1, ''} end
local settings = redis.call('GET', KEYS[2])
if settings and cjson.decode(settings).enabled == false then return {0, ''} end
local raw = redis.call('GET', KEYS[1])
if not raw then return {0, ''} end
local state = cjson.decode(raw)
if state.expiresAt <= now or (state.mode ~= 'silent' and state.mode ~= 'protection' and state.mode ~= 'attack') then return {0, ''} end
local indexType = redis.call('TYPE', KEYS[5]).ok
if indexType ~= 'none' and indexType ~= 'zset' then return redis.error_reply('WRONGTYPE summary index') end
local previous = redis.call('GET', KEYS[4])
local summary = previous and cjson.decode(previous) or {id = ARGV[2], count = 0, notBefore = 0}
summary.count = summary.count + 1
summary.startedAt = math.min(summary.startedAt or state.burstStartedAt or now, state.burstStartedAt or now)
summary.lastAt = now
summary.attack = summary.attack or state.mode == 'attack'
summary.notBefore = math.max(summary.notBefore, state.expiresAt)
redis.call('SET', KEYS[4], cjson.encode(summary), 'EX', ARGV[3])
redis.call('ZADD', KEYS[5], summary.notBefore, ARGV[1])
redis.call('SET', KEYS[3], '1', 'EX', ARGV[3])
return {1, ''}
