package raids

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	FollowDefenseQueueKey        = "twitch:follow-defense:queue"
	FollowDefenseMaxEventAgeMs   = 60000
	FollowDefenseQueueDataPrefix = "twitch:follow-defense:queue:data:"
	FollowDefenseQueueEventTTL   = 24 * 60 * 60
)

// DefenseKeys mirrors followDefenseKeys(channelID).
type DefenseKeys struct {
	Settings                 string
	State                    string
	Recent                   string
	Tracked                  string
	FollowDataPrefix         string
	BanDataPrefix            string
	CompletedPrefix          string
	Summary                  string
	SummaryLock              string
	SuppressionReceiptPrefix string
	Summaries                string
	Raid                     string
	RaidProjection           string
	ActiveChannels           string
}

func FollowDefenseKeys(channelID string) DefenseKeys {
	return DefenseKeys{
		Settings:                 "twitch:" + channelID + ":follow-defense:settings",
		State:                    "twitch:" + channelID + ":follow-defense:state",
		Recent:                   "twitch:" + channelID + ":follow-defense:recent",
		Tracked:                  "twitch:" + channelID + ":follow-defense:tracked",
		FollowDataPrefix:         "twitch:" + channelID + ":follow-defense:follow:",
		BanDataPrefix:            "twitch:" + channelID + ":follow-defense:ban:",
		CompletedPrefix:          "twitch:" + channelID + ":follow-defense:completed:",
		Summary:                  "twitch:" + channelID + ":follow-defense:summary",
		SummaryLock:              "twitch:" + channelID + ":follow-defense:summary-lock",
		SuppressionReceiptPrefix: "twitch:" + channelID + ":follow-defense:suppressed:",
		Summaries:                "twitch:follow-defense:summaries",
		Raid:                     "twitch:" + channelID + ":follow-defense:raid",
		RaidProjection:           "twitch:" + channelID + ":follow-defense:raid-projection",
		ActiveChannels:           "twitch:follow-defense:active-channels",
	}
}

func FollowDefenseQueueDataKey(eventID string) string {
	return FollowDefenseQueueDataPrefix + eventID
}

// DefenseCache is the narrow Valkey surface used by the follow-defense queue
// projection helpers.
type DefenseCache interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
	Get(ctx context.Context, key string) (string, bool, error)
}

type RedisDefenseCache struct {
	client redis.UniversalClient
}

func NewRedisDefenseCache(client redis.UniversalClient) *RedisDefenseCache {
	return &RedisDefenseCache{client: client}
}

func (c *RedisDefenseCache) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	return c.client.Eval(ctx, script, keys, args...).Result()
}

func (c *RedisDefenseCache) Get(ctx context.Context, key string) (string, bool, error) {
	value, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

const projectFollowDefenseStateLua = `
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
`

// ProjectStateResult mirrors projectFollowDefenseState's return value.
type ProjectStateResult struct {
	Changed bool
	State   *FollowDefenseState
	Token   string
}

func parseFollowDefenseState(raw string) *FollowDefenseState {
	if raw == "" {
		return nil
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil
	}
	if !jsTruthy(value) {
		return nil
	}
	if _, ok := value.(map[string]any); !ok {
		return nil
	}
	var state FollowDefenseState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return nil
	}
	return &state
}

func evalResultPair(result any) (int64, string, error) {
	var changed int64
	var raw string
	switch values := result.(type) {
	case []any:
		if len(values) > 0 {
			switch n := values[0].(type) {
			case int64:
				changed = n
			case int:
				changed = int64(n)
			case uint64:
				changed = int64(n)
			case string:
				changed, _ = strconv.ParseInt(n, 10, 64)
			case []byte:
				changed, _ = strconv.ParseInt(string(n), 10, 64)
			}
		}
		if len(values) > 1 {
			switch s := values[1].(type) {
			case string:
				raw = s
			case []byte:
				raw = string(s)
			}
		}
	default:
		return 0, "", fmt.Errorf("unexpected Lua result type %T", result)
	}
	return changed, raw, nil
}

// ProjectFollowDefenseState mirrors projectFollowDefenseState(channelID, mutation).
func ProjectFollowDefenseState(ctx context.Context, cache DefenseCache, channelID string, mutation StateMutation) (ProjectStateResult, error) {
	if mutation.Type == "" {
		mutation.Type = "repair"
	}
	keys := FollowDefenseKeys(channelID)
	var stateArg string
	switch {
	case mutation.Type == "refresh":
		if mutation.State != nil {
			encoded, err := MarshalJSONNoEscape(mutation.State)
			if err != nil {
				return ProjectStateResult{}, err
			}
			stateArg = string(encoded)
		} else {
			stateArg = "null"
		}
	case mutation.Type == "reset":
		stateArg = mutation.Token
	case mutation.Type == "repair":
		stateArg = ""
	default:
		if mutation.State != nil {
			copyState := *mutation.State
			copyState.Version = RandomUUID()
			encoded, err := MarshalJSONNoEscape(&copyState)
			if err != nil {
				return ProjectStateResult{}, err
			}
			stateArg = string(encoded)
		} else {
			stateArg = "null"
		}
	}
	expiresGuard := int64(0)
	if (mutation.Type == "transition" || mutation.Type == "refresh") && mutation.ModerationExpiresAt != 0 {
		expiresGuard = mutation.ModerationExpiresAt
	}
	preserve := "0"
	if mutation.Type == "manual" && mutation.PreserveExpiry {
		preserve = "1"
	}
	result, err := cache.Eval(ctx, projectFollowDefenseStateLua,
		[]string{keys.State, keys.ActiveChannels, keys.Tracked, keys.RaidProjection, keys.Summary},
		channelID, mutation.Type, stateArg, strconv.FormatInt(expiresGuard, 10), preserve,
	)
	if err != nil {
		return ProjectStateResult{}, err
	}
	changed, raw, err := evalResultPair(result)
	if err != nil {
		return ProjectStateResult{}, err
	}
	return ProjectStateResult{Changed: changed == 1, State: parseFollowDefenseState(raw), Token: raw}, nil
}

const applyDurableRaidMarkerLua = `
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
`

// ApplyDurableFollowDefenseRaidMarker mirrors
// applyDurableFollowDefenseRaidMarker(marker).
func ApplyDurableFollowDefenseRaidMarker(ctx context.Context, cache DefenseCache, marker RaidMarker, now time.Time) error {
	if marker.EventID == "" {
		return errors.New("Invalid durable raid marker identity or occurrence time")
	}
	if marker.ExpiresAt <= now.UnixMilli() {
		return nil
	}
	encoded, err := MarshalJSONNoEscape(marker)
	if err != nil {
		return err
	}
	_, err = cache.Eval(ctx, applyDurableRaidMarkerLua,
		[]string{FollowDefenseKeys(marker.ChannelID).Raid},
		string(encoded), strconv.FormatInt(marker.CreatedAt, 10),
		strconv.FormatInt(marker.ExpiresAt, 10), marker.EventID,
	)
	return err
}

// GetFollowDefenseStatus mirrors getFollowDefenseStatus(channelID).
func GetFollowDefenseStatus(ctx context.Context, cache DefenseCache, channelID string) (*FollowDefenseState, error) {
	raw, ok, err := cache.Get(ctx, FollowDefenseKeys(channelID).State)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return parseFollowDefenseState(raw), nil
}
