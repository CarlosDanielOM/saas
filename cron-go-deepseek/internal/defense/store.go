package defense

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/doc"
	twitchintegration "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/raids"
	"dimacron/internal/wire"
)

const (
	settingsCollectionName       = "follow_defense_settings"
	eventsubCollectionName       = "eventsubs"
	actionCollectionName         = "follow_defense_actions"
	attackLogCollectionName      = "follow_attack_logs"
	hateRaidSourceCollectionName = "follow_hate_raid_sources"
	usersCollectionName          = "users"
)

const suppressAnnouncementLua = `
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
`

const claimSummaryLua = `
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
`

const finalizeSummaryLua = `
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
`

// PlatformBackend implements Backend with platform Cache/Mongo and Twitch.
type PlatformBackend struct {
	env      *platform.Env
	db       *mongo.Database
	actions  ActionQueue
	baseline BaselineProvider

	sessions   *raids.MongoSessionStore
	settings   *mongo.Collection
	eventsubs  *mongo.Collection
	actionsCol *mongo.Collection
	attackLogs *mongo.Collection
	hateRaids  *mongo.Collection
	users      *mongo.Collection
	twitch     *twitchintegration.Client

	followDataTTLSeconds int64
}

// NewPlatformBackend builds the production backend over the already-resolved
// Mongo database and shared action/baseline providers.
func NewPlatformBackend(deps StoreDependencies) (*PlatformBackend, error) {
	env := deps.Env
	db := deps.Database
	if env == nil {
		return nil, errors.New("follow defense backend: environment is not configured")
	}
	if db == nil {
		return nil, errors.New("follow defense backend: Mongo database is not configured")
	}
	journal := true
	durable := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal})
	ttl := deps.FollowDataTTLSeconds
	if ttl < 3600 {
		ttl = 24 * 60 * 60
	}
	return &PlatformBackend{
		env:        env,
		db:         db,
		actions:    deps.Actions,
		baseline:   deps.Baseline,
		sessions:   raids.NewMongoSessionStore(db),
		settings:   db.Collection(settingsCollectionName),
		eventsubs:  db.Collection(eventsubCollectionName),
		actionsCol: db.Collection(actionCollectionName),
		attackLogs: db.Collection(attackLogCollectionName, durable),
		hateRaids:  db.Collection(hateRaidSourceCollectionName, durable),
		users:      db.Collection(usersCollectionName),
		twitch:     twitchintegration.New(env),

		followDataTTLSeconds: ttl,
	}, nil
}

func (s *PlatformBackend) clock() platform.Clock {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock
	}
	return platform.RealClock{}
}

func (s *PlatformBackend) nowMs() int64 {
	return s.clock().Now().UnixMilli()
}

func (s *PlatformBackend) cache(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if s == nil || s.env == nil || s.env.Cache == nil {
		return nil, errors.New("follow defense backend: cache client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := s.env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("follow defense backend: cache client is nil")
	}
	return client, nil
}

func (s *PlatformBackend) log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, level, defaultWorkerLabel, message, fields, opt)
}

func cacheGetString(ctx context.Context, client redis.UniversalClient, key string) (string, bool, error) {
	value, err := client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *PlatformBackend) Settings(ctx context.Context, channelID, fallbackChannel string) (RuntimeSettings, error) {
	client, err := s.cache(ctx, "followDefense.getSettings")
	if err != nil {
		return RuntimeSettings{}, err
	}
	keys := Keys(channelID)
	raw, ok, err := cacheGetString(ctx, client, keys.Settings)
	if err != nil {
		return RuntimeSettings{}, err
	}
	if ok && raw != "" {
		if cached, parsed := parseJSONAny(raw); parsed && jsTruthy(cached) {
			return NormalizeSettings(channelID, fallbackChannel, cached), nil
		}
	}
	var dbSettings bson.M
	err = s.settings.FindOne(ctx, bson.M{"channelID": channelID}, options.FindOne()).Decode(&dbSettings)
	if errors.Is(err, mongo.ErrNoDocuments) {
		dbSettings = nil
	} else if err != nil {
		return RuntimeSettings{}, err
	}
	settings := NormalizeSettings(channelID, fallbackChannel, dbSettings)
	encoded, err := marshalNoEscape(settings)
	if err != nil {
		return RuntimeSettings{}, err
	}
	if err := client.Set(ctx, keys.Settings, string(encoded), 0).Err(); err != nil {
		return RuntimeSettings{}, err
	}
	return settings, nil
}

func (s *PlatformBackend) CachedSettingsDisabled(ctx context.Context, channelID string) (bool, error) {
	client, err := s.cache(ctx, "isDisabledInCachedSettings")
	if err != nil {
		return false, err
	}
	raw, ok, err := cacheGetString(ctx, client, Keys(channelID).Settings)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return IsDisabledInCachedSettings(raw), nil
}

func parseStoredState(raw string) *FollowDefenseState {
	if raw == "" {
		return nil
	}
	value, ok := parseJSONAny(raw)
	if !ok || !jsTruthy(value) {
		return nil
	}
	var state FollowDefenseState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return nil
	}
	return &state
}

func (s *PlatformBackend) CachedState(ctx context.Context, channelID string) (*FollowDefenseState, error) {
	client, err := s.cache(ctx, "shouldSuppressFollowAlerts")
	if err != nil {
		return nil, err
	}
	raw, ok, err := cacheGetString(ctx, client, Keys(channelID).State)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return parseStoredState(raw), nil
}

func (s *PlatformBackend) ProjectState(ctx context.Context, channelID string, mutation StateMutation) (ProjectStateResult, error) {
	client, err := s.cache(ctx, "followDefense.projectState")
	if err != nil {
		return ProjectStateResult{}, err
	}
	return raids.ProjectFollowDefenseState(ctx, raids.NewRedisDefenseCache(client), channelID, mutation)
}

func (s *PlatformBackend) SaveFollowPayload(ctx context.Context, follow FollowPayload) error {
	client, err := s.cache(ctx, "followDefense.saveFollowPayload")
	if err != nil {
		return err
	}
	encoded, err := marshalNoEscape(follow)
	if err != nil {
		return err
	}
	key := Keys(follow.ChannelID).FollowDataPrefix + follow.EventID
	return client.Set(ctx, key, string(encoded), time.Duration(s.configFollowDataTTL())*time.Second).Err()
}

func (s *PlatformBackend) configFollowDataTTL() int64 {
	if s != nil && s.followDataTTLSeconds >= 3600 {
		return s.followDataTTLSeconds
	}
	return 24 * 60 * 60
}

func (s *PlatformBackend) GetFollowPayload(ctx context.Context, channelID, eventID string) (*FollowPayload, error) {
	client, err := s.cache(ctx, "followDefense.getFollowPayload")
	if err != nil {
		return nil, err
	}
	raw, ok, err := cacheGetString(ctx, client, Keys(channelID).FollowDataPrefix+eventID)
	if err != nil || !ok {
		return nil, err
	}
	return parseStoredFollow(raw), nil
}

func (s *PlatformBackend) GetFollowPayloads(ctx context.Context, channelID string, eventIDs []string) ([]*FollowPayload, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	client, err := s.cache(ctx, "followDefense.banTrackedFollows")
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(eventIDs))
	prefix := Keys(channelID).FollowDataPrefix
	for i, id := range eventIDs {
		keys[i] = prefix + id
	}
	rawValues, err := client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	out := make([]*FollowPayload, len(eventIDs))
	for i := range eventIDs {
		if i >= len(rawValues) || rawValues[i] == nil {
			continue
		}
		switch value := rawValues[i].(type) {
		case string:
			out[i] = parseStoredFollow(value)
		case []byte:
			out[i] = parseStoredFollow(string(value))
		}
	}
	return out, nil
}

func (s *PlatformBackend) GetRaidMarker(ctx context.Context, channelID string) (*RaidMarker, error) {
	client, err := s.cache(ctx, "followDefense.getRaidMarker")
	if err != nil {
		return nil, err
	}
	raw, ok, err := cacheGetString(ctx, client, Keys(channelID).Raid)
	if err != nil || !ok {
		return nil, err
	}
	marker := parseStoredRaidMarker(raw)
	if marker == nil || marker.ExpiresAt <= s.nowMs() {
		return nil, nil
	}
	return marker, nil
}

func (s *PlatformBackend) GetBanCacheResult(ctx context.Context, channelID, eventID string) (*BanCacheResult, error) {
	client, err := s.cache(ctx, "followDefense.getCachedBanResult")
	if err != nil {
		return nil, err
	}
	raw, ok, err := cacheGetString(ctx, client, Keys(channelID).BanDataPrefix+eventID)
	if err != nil || !ok {
		return nil, err
	}
	return parseStoredBanResult(raw), nil
}

func (s *PlatformBackend) AddRecentFollow(ctx context.Context, channelID, eventID string, score int64) error {
	client, err := s.cache(ctx, "followDefense.handleFollowEvent")
	if err != nil {
		return err
	}
	return client.ZAdd(ctx, Keys(channelID).Recent, redis.Z{Score: float64(score), Member: eventID}).Err()
}

func (s *PlatformBackend) TrimRecent(ctx context.Context, channelID string, cutoff int64) error {
	client, err := s.cache(ctx, "followDefense.handleFollowEvent")
	if err != nil {
		return err
	}
	return client.ZRemRangeByScore(ctx, Keys(channelID).Recent, "-inf", strconv.FormatInt(cutoff, 10)).Err()
}

func (s *PlatformBackend) AddTrackedFollow(ctx context.Context, channelID, eventID string, score int64) error {
	client, err := s.cache(ctx, "followDefense.addTrackedFollow")
	if err != nil {
		return err
	}
	return client.ZAdd(ctx, Keys(channelID).Tracked, redis.Z{Score: float64(score), Member: eventID}).Err()
}

func (s *PlatformBackend) AddRecentWindowToTracked(ctx context.Context, channelID string, windowStart, now int64) error {
	client, err := s.cache(ctx, "followDefense.addRecentWindowToTracked")
	if err != nil {
		return err
	}
	keys := Keys(channelID)
	eventIDs, err := client.ZRangeByScore(ctx, keys.Recent, &redis.ZRangeBy{
		Min: strconv.FormatInt(windowStart, 10),
		Max: strconv.FormatInt(now, 10),
	}).Result()
	if err != nil {
		return err
	}
	for _, eventID := range eventIDs {
		if err := client.ZAdd(ctx, keys.Tracked, redis.Z{Score: float64(now), Member: eventID}).Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *PlatformBackend) TrackedEventIDs(ctx context.Context, channelID string, now int64) ([]string, error) {
	client, err := s.cache(ctx, "followDefense.getTrackedEventIDs")
	if err != nil {
		return nil, err
	}
	return client.ZRangeByScore(ctx, Keys(channelID).Tracked, &redis.ZRangeBy{
		Min: "0",
		Max: strconv.FormatInt(now, 10),
	}).Result()
}

func (s *PlatformBackend) CountRecent(ctx context.Context, channelID string, min, max int64) (int64, error) {
	return s.zCount(ctx, Keys(channelID).Recent, min, max)
}

func (s *PlatformBackend) CountTracked(ctx context.Context, channelID string, min, max int64) (int64, error) {
	return s.zCount(ctx, Keys(channelID).Tracked, min, max)
}

func (s *PlatformBackend) zCount(ctx context.Context, key string, min, max int64) (int64, error) {
	client, err := s.cache(ctx, "followDefense.zCount")
	if err != nil {
		return 0, err
	}
	result, err := client.Do(ctx, "ZCOUNT", key, strconv.FormatInt(min, 10), strconv.FormatInt(max, 10)).Int64()
	if err != nil {
		return 0, err
	}
	return result, nil
}

func (s *PlatformBackend) ActiveChannels(ctx context.Context, now int64) ([]string, error) {
	client, err := s.cache(ctx, "expireFollowDefenseModes")
	if err != nil {
		return nil, err
	}
	return client.ZRangeByScore(ctx, Keys("").ActiveChannels, &redis.ZRangeBy{
		Min: "0",
		Max: strconv.FormatInt(now, 10),
	}).Result()
}

func (s *PlatformBackend) QueueDue(ctx context.Context, now int64, limit int) ([]string, error) {
	client, err := s.cache(ctx, "processFollowDefenseQueue")
	if err != nil {
		return nil, err
	}
	values, err := client.ZRangeByScore(ctx, QueueKey, &redis.ZRangeBy{
		Min: "0",
		Max: strconv.FormatInt(now, 10),
	}).Result()
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(values) > limit {
		values = values[:limit]
	}
	return values, nil
}

func (s *PlatformBackend) QueueData(ctx context.Context, eventID string) (string, bool, error) {
	client, err := s.cache(ctx, "processFollowDefenseQueue")
	if err != nil {
		return "", false, err
	}
	return cacheGetString(ctx, client, QueueDataKey(eventID))
}

func (s *PlatformBackend) QueueAck(ctx context.Context, eventID string) error {
	client, err := s.cache(ctx, "processFollowDefenseQueue")
	if err != nil {
		return err
	}
	if err := client.ZRem(ctx, QueueKey, eventID).Err(); err != nil {
		return err
	}
	return client.Del(ctx, QueueDataKey(eventID)).Err()
}

func (s *PlatformBackend) QueueRemove(ctx context.Context, eventID string) error {
	client, err := s.cache(ctx, "processFollowDefenseQueue")
	if err != nil {
		return err
	}
	return client.ZRem(ctx, QueueKey, eventID).Err()
}

func (s *PlatformBackend) QueueRetry(ctx context.Context, eventID string, at int64) error {
	client, err := s.cache(ctx, "processFollowDefenseQueue")
	if err != nil {
		return err
	}
	return client.ZAdd(ctx, QueueKey, redis.Z{Score: float64(at), Member: eventID}).Err()
}

func (s *PlatformBackend) Completed(ctx context.Context, channelID, eventID string) (bool, error) {
	client, err := s.cache(ctx, "processDurableFollowDefenseFollow")
	if err != nil {
		return false, err
	}
	value, ok, err := cacheGetString(ctx, client, Keys(channelID).CompletedPrefix+eventID)
	if err != nil {
		return false, err
	}
	return ok && value != "", nil
}

func (s *PlatformBackend) MarkCompleted(ctx context.Context, channelID, eventID string) error {
	client, err := s.cache(ctx, "processDurableFollowDefenseFollow")
	if err != nil {
		return err
	}
	return client.Set(ctx, Keys(channelID).CompletedPrefix+eventID, "1", time.Duration(s.configFollowDataTTL())*time.Second).Err()
}

func evalPair(result any) (int64, string, error) {
	switch values := result.(type) {
	case []any:
		var changed int64
		var raw string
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
			switch text := values[1].(type) {
			case string:
				raw = text
			case []byte:
				raw = string(text)
			}
		}
		return changed, raw, nil
	default:
		return 0, "", fmt.Errorf("unexpected Lua result type %T", result)
	}
}

func (s *PlatformBackend) SuppressAnnouncement(ctx context.Context, channelID, eventID string) (bool, error) {
	client, err := s.cache(ctx, "followDefense.suppressAnnouncement")
	if err != nil {
		return false, err
	}
	keys := Keys(channelID)
	receipt := keys.SuppressionReceiptPrefix + wire.SHA256Hex([]byte(eventID))
	result, err := client.Eval(ctx, suppressAnnouncementLua,
		[]string{keys.State, keys.Settings, receipt, keys.Summary, keys.Summaries},
		channelID, wire.UUIDv4(), strconv.Itoa(SummaryRetentionSeconds),
	).Result()
	if err != nil {
		return false, err
	}
	changed, _, err := evalPair(result)
	if err != nil {
		return false, err
	}
	return changed == 1, nil
}

func (s *PlatformBackend) DueSummaries(ctx context.Context, now int64, limit int) ([]string, error) {
	client, err := s.cache(ctx, "followDefense.summaries")
	if err != nil {
		return nil, err
	}
	rangeBy := &redis.ZRangeBy{
		Min: "0",
		Max: strconv.FormatInt(now, 10),
	}
	if limit > 0 {
		rangeBy.Offset = 0
		rangeBy.Count = int64(limit)
	}
	return client.ZRangeByScore(ctx, Keys("").Summaries, rangeBy).Result()
}

func (s *PlatformBackend) ClaimSummary(ctx context.Context, channelID, token string) (*StoredSummary, bool, error) {
	client, err := s.cache(ctx, "followDefense.summaries")
	if err != nil {
		return nil, false, err
	}
	keys := Keys(channelID)
	result, err := client.Eval(ctx, claimSummaryLua,
		[]string{keys.Summary, keys.State, keys.Summaries, keys.SummaryLock},
		channelID, token, strconv.Itoa(SummaryRetentionSeconds),
	).Result()
	if err != nil {
		return nil, false, err
	}
	changed, raw, err := evalPair(result)
	if err != nil {
		return nil, false, err
	}
	if changed != 1 {
		return nil, false, nil
	}
	var summary StoredSummary
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		return nil, false, err
	}
	return &summary, true, nil
}

func (s *PlatformBackend) FinalizeSummary(ctx context.Context, channelID, token, summaryID string, count int64, acked bool) error {
	client, err := s.cache(ctx, "followDefense.summaries")
	if err != nil {
		return err
	}
	keys := Keys(channelID)
	ack := "0"
	if acked {
		ack = "1"
	}
	return client.Eval(ctx, finalizeSummaryLua,
		[]string{keys.Summary, keys.Summaries, keys.SummaryLock},
		channelID, token, summaryID, strconv.FormatInt(count, 10), ack, strconv.Itoa(SummaryRetentionSeconds),
	).Err()
}

func (s *PlatformBackend) Preferences(ctx context.Context, channelID string) (SummaryPreferences, error) {
	// The account lookup mirrors getTwitchAccountById's catch-and-return-null
	// behavior, while settings/eventsub read errors propagate like Promise.all.
	streamer, lookupErr := s.twitch.GetTwitchAccountByID(ctx, channelID)
	if lookupErr != nil && ctx.Err() != nil {
		return SummaryPreferences{}, ctx.Err()
	}
	var eventsubDoc bson.M
	err := s.eventsubs.FindOne(ctx, bson.M{"channelID": channelID, "type": "channel.follow"}, options.FindOne()).Decode(&eventsubDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		eventsubDoc = nil
	} else if err != nil {
		return SummaryPreferences{}, err
	}
	var settingsDoc bson.M
	err = s.settings.FindOne(ctx, bson.M{"channelID": channelID}, options.FindOne()).Decode(&settingsDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		settingsDoc = nil
	} else if err != nil {
		return SummaryPreferences{}, err
	}
	enabled := streamer != nil && streamer.ChatEnabled != "false"
	if settingsDoc != nil {
		if value := doc.Get(settingsDoc, "enabled"); value != nil {
			if flag, ok := value.(bool); ok && !flag {
				enabled = false
			}
		}
	}
	if eventsubDoc != nil {
		if value := doc.Get(eventsubDoc, "enabled"); value != nil {
			if flag, ok := value.(bool); ok && !flag {
				enabled = false
			}
		}
		if enabled {
			message := doc.Get(eventsubDoc, "message")
			text, _ := message.(string)
			todayFollows := doc.Get(eventsubDoc, "todayFollows")
			if stringsTrim(text) == "" && !jsTruthy(todayFollows) {
				enabled = false
			}
		}
	}
	language := "en"
	if settingsDoc != nil && doc.String(settingsDoc, "language") == "es" {
		language = "es"
	}
	return SummaryPreferences{Enabled: enabled, Language: language}, nil
}

func (s *PlatformBackend) Outcomes(ctx context.Context, channelID string, startedAt, endedAt int64) (SummaryOutcome, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "kind", Value: "ban"},
			{Key: "followedAt", Value: bson.D{
				{Key: "$gte", Value: time.UnixMilli(startedAt - 5000).UTC()},
				{Key: "$lte", Value: time.UnixMilli(endedAt).UTC()},
			}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "createdAt", Value: -1}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$followerID"},
			{Key: "status", Value: bson.D{{Key: "$first", Value: "$status"}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$status"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
	}
	cursor, err := s.actionsCol.Aggregate(ctx, pipeline)
	if err != nil {
		return SummaryOutcome{}, err
	}
	defer cursor.Close(ctx)
	var outcome SummaryOutcome
	for cursor.Next(ctx) {
		var row bson.M
		if err := cursor.Decode(&row); err != nil {
			return SummaryOutcome{}, err
		}
		count := doc.Int(row, "count")
		switch doc.String(row, "_id") {
		case "succeeded":
			outcome.Banned += count
		case "pending", "processing":
			outcome.Pending += count
		}
	}
	if err := cursor.Err(); err != nil {
		return SummaryOutcome{}, err
	}
	return outcome, nil
}

func (s *PlatformBackend) SendChat(ctx context.Context, channelID, message string) (ChatResult, error) {
	logFn := func(ctx context.Context, level, message string, fields map[string]any) {
		if s.env == nil || s.env.Log == nil {
			return
		}
		_ = s.env.Log.Log(ctx, level, defaultWorkerLabel, message, fields, platform.LogOptions{
			Destination: platform.LogDestinationBoth,
			ChannelID:   channelID,
		})
	}
	result := ActionSendChat(ctx, s.env.Twitch, channelID, message, logFn)
	return ChatResult{Error: result.Error}, nil
}

func (s *PlatformBackend) RecordRaidFollow(ctx context.Context, follow FollowPayload) (*RaidSession, error) {
	client, err := s.cache(ctx, "raid-sessions")
	if err != nil {
		return nil, err
	}
	return raids.RecordRaidFollow(ctx, s.sessions, raids.NewRedisDefenseCache(client), s.clock(), followPayloadToRaidFollow(follow))
}

func (s *PlatformBackend) FindRaidSession(ctx context.Context, channelID string, at int64) (*RaidSession, error) {
	return raids.FindRaidSessionAt(ctx, s.sessions, channelID, at, s.clock().Now())
}

func (s *PlatformBackend) ApplyRaidSessionMarker(ctx context.Context, marker RaidMarker) error {
	client, err := s.cache(ctx, "raid-sessions")
	if err != nil {
		return err
	}
	return raids.ApplyRaidSessionMarkerWithDeps(ctx, s.sessions, raids.NewRedisDefenseCache(client), s.clock(), marker)
}

func parseAttackLog(raw bson.M) *AttackLog {
	if raw == nil {
		return nil
	}
	log := &AttackLog{
		TargetChannelID:    doc.String(raw, "targetChannelID"),
		TargetChannelLogin: doc.String(raw, "targetChannelLogin"),
		TargetChannelName:  doc.String(raw, "targetChannelName"),
		ModeTriggered:      doc.String(raw, "modeTriggered"),
		TriggeredBy:        doc.String(raw, "triggeredBy"),
		TotalFollows:       doc.Int(raw, "totalFollows"),
		Velocity:           doc.Float(raw, "velocity"),
		DurationSeconds:    doc.Int(raw, "durationSeconds"),
		IsRaid:             doc.Bool(raw, "isRaid"),
		IsHateRaid:         doc.Bool(raw, "isHateRaid"),
		CreatedAt:          doc.Time(raw, "createdAt"),
		UpdatedAt:          doc.Time(raw, "updatedAt"),
	}
	switch id := doc.Get(raw, "_id").(type) {
	case bson.ObjectID:
		log.ID = id
	case string:
		if parsed, err := bson.ObjectIDFromHex(id); err == nil {
			log.ID = parsed
		}
	}
	if raidInfo := doc.Map(raw, "raidInfo"); raidInfo != nil {
		log.RaidInfo = &AttackRaidInfo{
			RaiderChannelID:    doc.String(raidInfo, "raiderChannelID"),
			RaiderChannelLogin: doc.String(raidInfo, "raiderChannelLogin"),
			RaiderChannelName:  doc.String(raidInfo, "raiderChannelName"),
			RaidViewers:        doc.Int(raidInfo, "raidViewers"),
		}
	}
	tracked := doc.Array(raw, "trackedFollows")
	if tracked != nil {
		log.TrackedFollows = make([]AttackTrackedFollow, 0, len(tracked))
		for _, item := range tracked {
			entryMap := doc.Map(item)
			if entryMap == nil {
				continue
			}
			entry := AttackTrackedFollow{
				EventID:       doc.String(entryMap, "eventID"),
				FollowerID:    doc.String(entryMap, "followerID"),
				FollowerLogin: doc.String(entryMap, "followerLogin"),
				FollowerName:  doc.String(entryMap, "followerName"),
				FollowedAt:    doc.Time(entryMap, "followedAt"),
				Banned:        doc.Bool(entryMap, "banned"),
			}
			if value := doc.Get(entryMap, "banStatus"); value != nil {
				status := int(doc.Int(entryMap, "banStatus"))
				entry.BanStatus = &status
			}
			if value := doc.Get(entryMap, "banMessage"); value != nil {
				message := doc.String(entryMap, "banMessage")
				entry.BanMessage = &message
			}
			log.TrackedFollows = append(log.TrackedFollows, entry)
		}
	}
	return log
}

func (s *PlatformBackend) FindAttackLog(ctx context.Context, id bson.ObjectID) (*AttackLog, error) {
	var raw bson.M
	err := s.attackLogs.FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseAttackLog(raw), nil
}

func attackLogDocument(log *AttackLog) bson.M {
	tracked := make([]bson.M, 0, len(log.TrackedFollows))
	for _, follow := range log.TrackedFollows {
		item := bson.M{
			"followerID":    follow.FollowerID,
			"followerLogin": follow.FollowerLogin,
			"followerName":  follow.FollowerName,
			"followedAt":    follow.FollowedAt,
			"eventID":       follow.EventID,
			"banned":        follow.Banned,
		}
		if follow.BanStatus != nil {
			item["banStatus"] = *follow.BanStatus
		}
		if follow.BanMessage != nil {
			item["banMessage"] = *follow.BanMessage
		}
		tracked = append(tracked, item)
	}
	document := bson.M{
		"_id":                log.ID,
		"targetChannelID":    log.TargetChannelID,
		"targetChannelLogin": log.TargetChannelLogin,
		"targetChannelName":  log.TargetChannelName,
		"modeTriggered":      log.ModeTriggered,
		"triggeredBy":        log.TriggeredBy,
		"totalFollows":       log.TotalFollows,
		"velocity":           log.Velocity,
		"durationSeconds":    log.DurationSeconds,
		"isRaid":             log.IsRaid,
		"trackedFollows":     tracked,
		"isHateRaid":         log.IsHateRaid,
		"createdAt":          log.CreatedAt,
		"updatedAt":          log.UpdatedAt,
	}
	if log.RaidInfo != nil {
		document["raidInfo"] = bson.M{
			"raiderChannelID":    log.RaidInfo.RaiderChannelID,
			"raiderChannelLogin": log.RaidInfo.RaiderChannelLogin,
			"raiderChannelName":  log.RaidInfo.RaiderChannelName,
			"raidViewers":        log.RaidInfo.RaidViewers,
		}
	}
	return document
}

func (s *PlatformBackend) CreateAttackLog(ctx context.Context, id bson.ObjectID, log *AttackLog) (*AttackLog, error) {
	if log.CreatedAt.IsZero() {
		now := time.UnixMilli(s.nowMs()).UTC()
		log.CreatedAt = now
	}
	if log.UpdatedAt.IsZero() {
		log.UpdatedAt = log.CreatedAt
	}
	log.ID = id
	_, err := s.attackLogs.InsertOne(ctx, attackLogDocument(log))
	if err == nil {
		return log, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return nil, err
	}
	existing, findErr := s.FindAttackLog(ctx, id)
	if findErr != nil {
		return nil, findErr
	}
	if existing == nil {
		return nil, err
	}
	return existing, nil
}

func (s *PlatformBackend) UpdateHateRaidSource(ctx context.Context, logID bson.ObjectID, log *AttackLog) error {
	if log == nil || log.RaidInfo == nil {
		return nil
	}
	now := time.UnixMilli(s.nowMs()).UTC()
	source := bson.M{
		"targetChannelID": log.TargetChannelID,
		"raiderChannelID": log.RaidInfo.RaiderChannelID,
	}
	filter := bson.M{
		"targetChannelID": log.TargetChannelID,
		"raiderChannelID": log.RaidInfo.RaiderChannelID,
		"appliedLogIDs":   bson.M{"$ne": logID},
	}
	update := bson.M{
		"$set": bson.M{
			"targetChannelLogin": log.TargetChannelLogin,
			"targetChannelName":  log.TargetChannelName,
			"raiderChannelLogin": log.RaidInfo.RaiderChannelLogin,
			"raiderChannelName":  log.RaidInfo.RaiderChannelName,
			"updatedAt":          now,
		},
		"$setOnInsert": bson.M{"createdAt": now},
		"$inc":         bson.M{"count": 1},
		"$addToSet":    bson.M{"appliedLogIDs": logID},
		"$min":         bson.M{"firstSeenAt": log.CreatedAt},
		"$max":         bson.M{"lastSeenAt": log.CreatedAt},
	}
	_, err := s.hateRaids.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	if err == nil {
		return nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return err
	}
	result, updateErr := s.hateRaids.UpdateOne(ctx, filter, update)
	if updateErr != nil {
		return updateErr
	}
	if result.MatchedCount > 0 {
		return nil
	}
	existsFilter := bson.M{
		"targetChannelID": source["targetChannelID"],
		"raiderChannelID": source["raiderChannelID"],
		"appliedLogIDs":   logID,
	}
	var existing bson.M
	findErr := s.hateRaids.FindOne(ctx, existsFilter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&existing)
	if findErr == nil {
		return nil
	}
	if errors.Is(findErr, mongo.ErrNoDocuments) {
		return err
	}
	return findErr
}

func (s *PlatformBackend) UserExists(ctx context.Context, channelID string) (bool, error) {
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}}
	var out bson.M
	err := s.users.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
