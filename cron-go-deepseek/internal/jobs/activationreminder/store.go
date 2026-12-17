package activationreminder

import (
	"context"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/integrations/email"
	"dimacron/internal/platform"
)

const usersCollection = "users"

type store struct {
	env        *platform.Env
	collection *mongo.Collection
	cache      goredis.UniversalClient
	lockKey    string
}

func newStore(env *platform.Env, cache goredis.UniversalClient, db *mongo.Database, lockKey string) *store {
	return &store{
		env:        env,
		collection: db.Collection(usersCollection),
		cache:      cache,
		lockKey:    lockKey,
	}
}

func (s *store) Now() time.Time {
	return platform.Now(s.env)
}

func (s *store) AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	return redisadapter.AcquireLease(ctx, s.cache, s.lockKey, token, ttl)
}

func (s *store) ReleaseLock(ctx context.Context, token string) error {
	return redisadapter.ReleaseLease(ctx, s.cache, s.lockKey, token)
}

// buildUserQuery mirrors the baseline eligibility filter:
// accounts.actived=false, created_at < cutoff, reminder_sent_at null/absent,
// and an existing email field that is not the empty string.
func buildUserQuery(cutoff time.Time) bson.M {
	return bson.M{
		"accounts.actived": false,
		"created_at":       bson.M{"$lt": cutoff},
		"reminder_sent_at": bson.M{"$in": bson.A{nil, nil}},
		"email":            bson.M{"$exists": true, "$ne": ""},
	}
}

func (s *store) FindUsers(ctx context.Context, cutoff time.Time, limit int64) ([]map[string]any, error) {
	cursor, err := s.collection.Find(ctx, buildUserQuery(cutoff), options.Find().SetLimit(limit))
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cursor.Close(closeCtx)
	}()
	users := make([]map[string]any, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		users = append(users, map[string]any(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

func (s *store) MarkReminderSent(ctx context.Context, id any, sentAt time.Time) error {
	_, err := s.collection.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "reminder_sent_at", Value: sentAt}}}},
	)
	return err
}

func (s *store) SendReminder(ctx context.Context, to, subject, html string) error {
	return email.Send(ctx, s.env, to, subject, html)
}

func (s *store) SignActivationToken(ctx context.Context, userID, twitchLogin string) string {
	return email.SignActivationToken(ctx, s.env, userID, twitchLogin)
}

func (s *store) ActivationBaseURL() string {
	return email.ActivationBaseURL(s.env)
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any) {
	if s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, level, logWorker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}
