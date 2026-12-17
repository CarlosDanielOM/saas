local stateType = redis.call('TYPE', KEYS[1]).ok
local indexType = redis.call('TYPE', KEYS[2]).ok
local trackedType = redis.call('TYPE', KEYS[3]).ok
if (stateType ~= 'none' and stateType ~= 'string') or
   (indexType ~= 'none' and indexType ~= 'zset') or
   (trackedType ~= 'none' and trackedType ~= 'zset') then
    return redis.error_reply('WRONGTYPE follow defense state projection')
end
local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
local raw = redis.call('GET', KEYS[1])
local current = raw and cjson.decode(raw) or nil
local function project(state)
    if state and state.expiresAt > 0 then
        redis.call('ZADD', KEYS[2], state.expiresAt, ARGV[1])
    else
        redis.call('ZREM', KEYS[2], ARGV[1])
    end
end
local function unchanged()
    project(current)
    return {0, raw or ''}
end
if ARGV[2] == 'repair' then return unchanged() end
if ARGV[2] == 'reset' then
    if not raw or raw ~= ARGV[3] or current.expiresAt > now then return unchanged() end
    redis.call('DEL', KEYS[1], KEYS[3])
    redis.call('ZREM', KEYS[2], ARGV[1])
    return {1, ''}
end
local incoming = cjson.decode(ARGV[3])
if incoming.expiresAt <= now or (tonumber(ARGV[4]) > 0 and tonumber(ARGV[4]) <= now) then
    return unchanged()
end
local active = current and current.expiresAt > now
if ARGV[2] == 'refresh' then
    -- Extend only the observed live wave. Never recreate a reset/expired mode or replace a manual winner.
    if not active or (current.version or '') ~= (incoming.version or '') or
       current.mode ~= incoming.mode or current.modeStartedAt ~= incoming.modeStartedAt then return unchanged() end
    if incoming.expiresAt <= current.expiresAt then return unchanged() end
    current.expiresAt = incoming.expiresAt
    current.lastUpdatedAt = now
    local refreshed = cjson.encode(current)
    redis.call('SET', KEYS[1], refreshed)
    project(current)
    return {1, refreshed}
end
if ARGV[2] == 'session_attack' and (not active or current.mode == 'normal' or current.raidSessionID ~= incoming.raidSessionID) then return unchanged() end
if ARGV[2] == 'raid' then
    local lastRaid = tonumber(redis.call('GET', KEYS[4]) or '0')
    if lastRaid >= (incoming.raidStartedAt or 0) then return unchanged() end
    redis.call('SET', KEYS[4], tostring(incoming.raidStartedAt), 'EX', 259200)
    if current and (current.raidStartedAt or 0) >= (incoming.raidStartedAt or 0) then return unchanged() end
    -- A raid may reset/carry an existing defense, but cannot activate one.
    -- Fence ignored raids too, so a retry cannot affect a later wave.
    if not active or (current.mode ~= 'protection' and current.mode ~= 'attack') then return unchanged() end
    redis.call('DEL', KEYS[3])
elseif ARGV[2] == 'transition' then
    local rank = {normal = 0, silent = 1, protection = 2, attack = 3}
    if active and rank[current.mode] >= rank[incoming.mode] then return unchanged() end
else
    -- A queued older command must not replace a newer mode. The same command may finish its configured-duration write.
    if current and current.modeStartedAt > incoming.modeStartedAt then return unchanged() end
    if ARGV[5] ~= '1' and current and current.modeStartedAt == incoming.modeStartedAt and
       current.manualEventID and current.manualEventID ~= incoming.manualEventID then return unchanged() end
    if incoming.channelLogin == '' and current then incoming.channelLogin = current.channelLogin end
    if incoming.channelName == '' and current then incoming.channelName = current.channelName end
    if ARGV[5] == '1' and active then incoming.expiresAt = current.expiresAt end
end
if active and ARGV[2] ~= 'raid' then
    incoming.burstStartedAt = current.burstStartedAt
    incoming.raidSessionID = incoming.raidSessionID or current.raidSessionID
    incoming.raidStartedAt = incoming.raidStartedAt or current.raidStartedAt
    incoming.raidRequestID = incoming.raidRequestID or current.raidRequestID
end
if incoming.mode == 'attack' then
    local rawSummary = redis.call('GET', KEYS[5])
    if rawSummary then
        local summary = cjson.decode(rawSummary)
        summary.attack = true
        redis.call('SET', KEYS[5], cjson.encode(summary), 'EX', 172800)
    end
end
local nextRaw = cjson.encode(incoming)
redis.call('SET', KEYS[1], nextRaw)
project(incoming)
return {1, nextRaw}
