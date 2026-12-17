local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
if tonumber(ARGV[3]) <= now then return 0 end
local raw = redis.call('GET', KEYS[1])
if raw then
    local previous = cjson.decode(raw)
    if previous.createdAt > tonumber(ARGV[2]) then return 0 end
    if previous.createdAt == tonumber(ARGV[2]) and (previous.eventID or '') >= ARGV[4] then return 0 end
end
redis.call('SET', KEYS[1], ARGV[1], 'PXAT', ARGV[3])
return 1
