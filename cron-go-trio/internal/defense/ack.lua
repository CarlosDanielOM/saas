if redis.call('GET', KEYS[3]) ~= ARGV[2] then return {0, ''} end
local raw = redis.call('GET', KEYS[1])
if raw then
    local summary = cjson.decode(raw)
    if summary.id == ARGV[3] then
        if ARGV[5] == '1' then summary.count = math.max(0, summary.count - tonumber(ARGV[4]))
        else
            local clock = redis.call('TIME')
            local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
            -- The delivery deadline stays fixed while transient errors back off.
            redis.call('ZADD', KEYS[2], now + 30000, ARGV[1])
        end
        if summary.count == 0 then
            redis.call('DEL', KEYS[1]); redis.call('ZREM', KEYS[2], ARGV[1])
        else redis.call('SET', KEYS[1], cjson.encode(summary), 'EX', ARGV[6]) end
    end
end
redis.call('DEL', KEYS[3])
return {1, ''}
