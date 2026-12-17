package announcements

import (
	"context"
	"errors"
	"strconv"
	"sync"

	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/defense"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/shared"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	followCountTTLSeconds = 60 * 60 * 48

	incrementFollowCountScript = `
local existing = redis.call('GET', KEYS[2])
if existing then return tonumber(existing) end
local count = redis.call('INCR', KEYS[1])
redis.call('SET', KEYS[2], tostring(count), 'EX', ARGV[1])
return count
`
)

type cachedRuntime struct {
	mu      sync.Mutex
	clients map[*core.Env]*commands.Client
}

var runtimeCache = cachedRuntime{clients: map[*core.Env]*commands.Client{}}

func getCommandsClient(env *core.Env) (*commands.Client, error) {
	if env == nil {
		return nil, errors.New("announcements: core.Env is required")
	}
	runtimeCache.mu.Lock()
	defer runtimeCache.mu.Unlock()
	if existing, ok := runtimeCache.clients[env]; ok {
		return existing, nil
	}
	client, err := commands.New(env)
	if err != nil {
		return nil, err
	}
	runtimeCache.clients[env] = client
	return client, nil
}

// Close flushes and releases any cached commands.Client associated with env.
func Close(ctx context.Context, env *core.Env) error {
	if env == nil {
		return nil
	}
	runtimeCache.mu.Lock()
	client, ok := runtimeCache.clients[env]
	if ok {
		delete(runtimeCache.clients, env)
	}
	runtimeCache.mu.Unlock()
	if !ok || client == nil {
		return nil
	}
	return client.Close(ctx)
}

type storeDeps struct {
	env *core.Env
	tw  *twitch.Client
	cmd *commands.Client
	del chatDeliverer
}

func newStoreDeps(env *core.Env) (*storeDeps, error) {
	if env == nil {
		return nil, errors.New("announcements: core.Env is required")
	}
	cmd, err := getCommandsClient(env)
	if err != nil {
		return nil, err
	}
	tw := twitch.New(env)
	return &storeDeps{
		env: env,
		tw:  tw,
		cmd: cmd,
		del: chatDeliverer{
			renderer:  cmd,
			sender:    tw,
			deliverer: cmd.Delivery,
			activity:  cmd.Activity,
			log:       env.Log,
		},
	}, nil
}

func (s *storeDeps) db(ctx context.Context, caller string) (*mongo.Database, error) {
	if s.env.Mongo == nil {
		return nil, errors.New("announcements: mongo provider is not configured")
	}
	return s.env.Mongo.Database(ctx, caller)
}

func (s *storeDeps) GetStreamer(ctx context.Context, channelID string) (*StreamerState, error) {
	return s.tw.AnnouncementState(ctx, channelID)
}

func (s *storeDeps) GetEventsubConfig(ctx context.Context, channelID, origEventType string) (*EventsubConfig, error) {
	db, err := s.db(ctx, "ChatAnnouncements.eventsub")
	if err != nil {
		return nil, err
	}
	coll := db.Collection("eventsubs")
	var row bson.M
	if IsBitsEventType(origEventType) {
		err = coll.FindOne(ctx, bson.M{"channelID": channelID, "type": CanonicalBitsEventType}).Decode(&row)
		if errors.Is(err, mongo.ErrNoDocuments) {
			err = coll.FindOne(ctx, bson.M{
				"channelID": channelID,
				"type":      bson.M{"$in": LegacyBitsEventTypes},
			}).Decode(&row)
		}
	} else {
		err = coll.FindOne(ctx, bson.M{"channelID": channelID, "type": origEventType}).Decode(&row)
	}
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeEventsubConfig(row, origEventType), nil
}

func decodeEventsubConfig(row bson.M, fallbackType string) *EventsubConfig {
	cfg := defaultConfig(fallbackType)
	if row == nil {
		return cfg
	}
	cfg.ID = shared.ObjectIDString(row["_id"])
	if v, ok := row["enabled"]; ok {
		cfg.Enabled = doc.Bool(v)
	}
	cfg.Message = doc.String(row, "message")
	if t := doc.String(row, "type"); t != "" {
		cfg.Type = t
	}
	if tiers := doc.Array(row, "cheerTiers"); tiers != nil {
		cfg.CheerTiers = tiers
	}
	cfg.TodayFollows = doc.Truthy(row["todayFollows"])
	if v, ok := row["watchStreakEnabled"]; ok && v == false {
		cfg.WatchStreakEnabled = boolPtr(false)
	}
	cfg.ModiversaryMessage = doc.String(row, "modiversaryMessage")
	if v, ok := row["modiversaryEnabled"]; ok && v == false {
		cfg.ModiversaryEnabled = boolPtr(false)
	}
	cfg.Raw = row
	return cfg
}

func (s *storeDeps) GetBitsRules(ctx context.Context, channelID string, config *EventsubConfig) ([]BitsRule, error) {
	db, err := s.db(ctx, "ChatAnnouncements.bitsRules")
	if err != nil {
		return nil, err
	}
	var stored bson.M
	err = db.Collection("bits_rules").FindOne(ctx, bson.M{"_id": channelID}).Decode(&stored)
	if errors.Is(err, mongo.ErrNoDocuments) {
		var tiers []any
		if config != nil {
			tiers = config.CheerTiers
		}
		return RulesFromLegacyTiers(tiers), nil
	}
	if err != nil {
		return nil, err
	}
	return decodeStoredBitsRules(doc.Array(stored, "rules")), nil
}

func (s *storeDeps) ShouldSkipLegacyBits(ctx context.Context, event domain.Event, origEventType string) (bool, error) {
	if !IsLegacyBitsEventType(origEventType) {
		return false, nil
	}
	db, err := s.db(ctx, "ChatAnnouncements.legacyBits")
	if err != nil {
		return false, err
	}
	opts := options.FindOne().
		SetSort(bson.D{{Key: "created_at", Value: 1}}).
		SetProjection(bson.M{"created_at": 1})
	var canonical bson.M
	err = db.Collection("eventsubs").FindOne(ctx, bson.M{
		"channelID": event.ChannelID,
		"type":      CanonicalBitsEventType,
		"enabled":   true,
	}, opts).Decode(&canonical)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return isCanonicalBitsActiveAt(canonical["created_at"], event.OccurredAt.UnixMilli()), nil
}

func isCanonicalBitsActiveAt(rawCreatedAt any, eventOccurredAtMs int64) bool {
	createdAt := doc.Time(rawCreatedAt)
	if createdAt.IsZero() {
		return true
	}
	return createdAt.UnixMilli() <= eventOccurredAtMs
}

func (s *storeDeps) IncrementFollowCount(ctx context.Context, channelID, eventKey string) (int64, error) {
	if s.env.Redis == nil {
		return 0, errors.New("announcements: redis provider is not configured")
	}
	cache, err := s.env.Redis.Client(ctx, "chatAnnouncementFollowCount")
	if err != nil {
		return 0, err
	}
	keys := []string{
		channelID + ":follows:count",
		channelID + ":follows:event:" + eventKey,
	}
	count, err := cache.Eval(ctx, incrementFollowCountScript, keys, strconv.Itoa(followCountTTLSeconds)).Int64()
	if err != nil {
		return 0, err
	}
	if count < 1 {
		return 0, errors.New("Failed to assign a durable follow count")
	}
	return count, nil
}

func (s *storeDeps) ShouldSuppressFollowAlerts(ctx context.Context, channelID, eventID string) (bool, error) {
	return defense.ShouldSuppressFollowAlerts(ctx, s.env, channelID, eventID)
}

func (s *storeDeps) SendMessage(ctx context.Context, channelID, message string, sendCtx *SendContext) (SendResult, error) {
	return s.del.send(ctx, channelID, message, sendCtx)
}

func (s *storeDeps) HasCommands(ctx context.Context, channelID string) (bool, error) {
	db, err := s.db(ctx, "AccountHealth.commands")
	if err != nil {
		return false, err
	}
	err = db.Collection("commands").FindOne(
		ctx,
		bson.M{"channelID": channelID},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *storeDeps) GetLanguage(ctx context.Context, channelID string) (string, error) {
	db, err := s.db(ctx, "ChatAnnouncements.language")
	if err != nil {
		return "en", err
	}
	var user bson.M
	err = db.Collection("users").FindOne(
		ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"id": channelID, "type": "twitch"}}},
		options.FindOne().SetProjection(bson.M{"language": 1}),
	).Decode(&user)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "en", nil
	}
	if err != nil {
		return "en", err
	}
	if doc.String(user, "language") == "es" {
		return "es", nil
	}
	return "en", nil
}

func newerLifecycleFilter(event domain.Event) bson.M {
	return bson.M{
		"channelID": event.ChannelID,
		"source":    bson.M{"$ne": sourceTwitchEventsubTest},
		"type":      bson.M{"$in": bson.A{"stream.started", "stream.ended"}},
		"$or": bson.A{
			bson.M{"occurredAt": bson.M{"$gt": event.OccurredAt}},
			bson.M{"occurredAt": event.OccurredAt, "_id": bson.M{"$gt": event.ID}},
		},
	}
}

func (s *storeDeps) HasNewerLifecycleEvent(ctx context.Context, event domain.Event) (bool, error) {
	db, err := s.db(ctx, "ChatAnnouncements.lifecycle")
	if err != nil {
		return false, err
	}
	err = db.Collection("domain_events").FindOne(
		ctx,
		newerLifecycleFilter(event),
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *storeDeps) RecordAlert(source AlertSource, decision AlertDecision) {
	recordAlertSafe(s.cmd.Activity, source, decision)
}
