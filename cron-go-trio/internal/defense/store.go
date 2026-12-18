package defense

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type M = bson.M

const (
	actions        = "follow_defense_actions"
	controls       = "follow_defense_controls"
	settings       = "follow_defense_settings"
	logs           = "follow_attack_logs"
	sources        = "follow_hate_raid_sources"
	queue          = "twitch:follow-defense:queue"
	activeChannels = "twitch:follow-defense:active-channels"
	summaries      = "twitch:follow-defense:summaries"
	maxAge         = 60000
)

// MaintenanceDueQueues returns the sorted sets drained by one maintenance pass.
func MaintenanceDueQueues() []string { return []string{queue, activeChannels, summaries} }

var epoch = time.UnixMilli(0).UTC()

// SendChat is supplied by the jobs so command functions may depend on the
// suppression API without introducing an import cycle.
type SendChat func(context.Context, string, string) twitch.ChatResult

type service struct {
	send  SendChat
	stop  context.Context
	env   *core.Env
	db    *mongo.Database
	cache *redis.Client
}

func open(ctx context.Context, env *core.Env, caller string) (*service, error) {
	db, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	return &service{env: env, db: db}, nil
}

func (s *service) connectCache(ctx context.Context) error {
	if s.cache != nil {
		return nil
	}
	cache, err := s.env.Redis.Client(ctx, "followDefense")
	if err == nil {
		s.cache = cache
	}
	return err
}
func (s *service) stopping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.stop != nil {
		return s.stop.Err()
	}
	return nil
}

func (s *service) now() time.Time { return s.env.Clock.Now().UTC().Truncate(time.Millisecond) }

func (s *service) ms() int64 { return s.now().UnixMilli() }

func (s *service) coll(name string) *mongo.Collection {
	journal := true
	return s.db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal}))
}

func one(result *mongo.SingleResult) (M, error) {
	var row M
	err := result.Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return row, err
}

func rows(ctx context.Context, cur *mongo.Cursor, err error) ([]M, error) {
	if err != nil {
		return nil, err
	}
	var result []M
	err = cur.All(ctx, &result)
	return result, err
}

func (s *service) find(ctx context.Context, name string, filter M, opts ...options.Lister[options.FindOptions]) ([]M, error) {
	c, err := s.coll(name).Find(ctx, filter, opts...)
	return rows(ctx, c, err)
}

func (s *service) aggregate(ctx context.Context, name string, p mongo.Pipeline) ([]M, error) {
	c, err := s.coll(name).Aggregate(ctx, p)
	return rows(ctx, c, err)
}

func key(channel, suffix string) string { return "twitch:" + channel + ":follow-defense:" + suffix }

func get(ctx context.Context, c *redis.Client, k string) (string, error) {
	v, err := c.Get(ctx, k).Result()
	if err == redis.Nil {
		return "", nil
	}
	return v, err
}

func parse(raw any) M {
	var m M
	if json.Unmarshal([]byte(str(raw)), &m) != nil {
		return nil
	}
	return m
}

func cached(ctx context.Context, c *redis.Client, k string) (M, error) {
	v, err := get(ctx, c, k)
	return parse(v), err
}

func (s *service) put(ctx context.Context, k string, m M, ttl time.Duration) error {
	raw, err := doc.Marshal(m)
	if err != nil {
		return err
	}
	return s.cache.Set(ctx, k, raw, ttl).Err()
}

func decimal(n int64) string { return strconv.FormatInt(n, 10) }

func config(env *core.Env, name string, fallback, minimum int64) int64 {
	raw := env.Vars.Get("FOLLOW_DEFENSE_" + name)
	n := doc.StringToNumber(raw)
	if raw == "" || !doc.IsFinite(n) {
		return fallback
	}
	return max(minimum, int64(n))
}

func ttl(env *core.Env) time.Duration {
	return time.Duration(config(env, "FOLLOW_DATA_TTL_SECONDS", 86400, 3600)) * time.Second
}

func str(v any) string { return doc.String(v) }

func num(v any) float64 { return doc.Number(v) }

func integer(v any) int64 { return doc.Int(v) }

func date(v any) time.Time { return doc.Time(v).Truncate(time.Millisecond) }
