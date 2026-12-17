package freecreditreset

import (
	"context"
	"errors"
	"time"

	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/billing"
	"dimacron/internal/doc"
	polarintegration "dimacron/internal/integrations/polar"
	"dimacron/internal/platform"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type grantAIUsageClient interface {
	GrantAIUsage(context.Context, polarintegration.AIGrant) (platform.Delivery, error)
}

type store struct {
	env   *platform.Env
	cfg   Config
	coll  *mongo.Collection
	cache redis.UniversalClient
	polar *billing.PolarClient
}

func newStore(env *platform.Env, cfg Config, db *mongo.Database, cache redis.UniversalClient) *store {
	return &store{
		env:   env,
		cfg:   cfg,
		coll:  db.Collection("users"),
		cache: cache,
		polar: billing.NewPolarClient(env),
	}
}

func (s *store) FindBatch(ctx context.Context, lastID any, limit int64, now time.Time) ([]User, error) {
	filter := bson.D{
		{Key: "plan_tier", Value: "free"},
		{Key: "polar_sh_customer_id", Value: bson.D{
			{Key: "$exists", Value: true},
			{Key: "$nin", Value: bson.A{nil, ""}},
		}},
		{Key: "created_at", Value: bson.D{{Key: "$lte", Value: now}}},
	}
	if lastID != nil {
		filter = append(filter, bson.E{Key: "_id", Value: bson.D{{Key: "$gt", Value: lastID}}})
	}
	projection := bson.D{
		{Key: "_id", Value: 1},
		{Key: "plan_tier", Value: 1},
		{Key: "polar_sh_customer_id", Value: 1},
		{Key: "created_at", Value: 1},
		{Key: "accounts", Value: 1},
		{Key: "free_credit_reset", Value: 1},
	}
	cursor, err := s.coll.Find(
		ctx,
		filter,
		options.Find().SetProjection(projection).SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(limit),
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cursor.Close(context.Background()) }()
	var users []User
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		users = append(users, userFromDoc(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

func (s *store) InitializeBaseline(ctx context.Context, user User, period billing.FreeCreditPeriod, externalID string, now time.Time) (bool, error) {
	filter := bson.D{
		{Key: "_id", Value: user.ID},
		{Key: "plan_tier", Value: "free"},
		{Key: "free_credit_reset", Value: bson.D{{Key: "$exists", Value: false}}},
	}
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "free_credit_reset", Value: bson.D{
			{Key: "periodStart", Value: period.Start},
			{Key: "periodEnd", Value: period.End},
			{Key: "status", Value: "initialized"},
			{Key: "credits", Value: int64(0)},
			{Key: "externalId", Value: externalID},
			{Key: "updatedAt", Value: now},
			{Key: "completedAt", Value: nil},
		}},
		{Key: "updated_at", Value: now},
	}}}
	return s.modified(ctx, filter, update)
}

func (s *store) ClaimReset(ctx context.Context, user User, period billing.FreeCreditPeriod, credits int64, externalID string, now time.Time) (bool, error) {
	filter := bson.D{
		{Key: "_id", Value: user.ID},
		{Key: "plan_tier", Value: "free"},
		{Key: "polar_sh_customer_id", Value: user.PolarCustomerID},
		{Key: "free_credit_reset.periodStart", Value: bson.D{{Key: "$lt", Value: period.Start}}},
		{Key: "free_credit_reset.status", Value: bson.D{{Key: "$ne", Value: "pending"}}},
	}
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "free_credit_reset", Value: bson.D{
			{Key: "periodStart", Value: period.Start},
			{Key: "periodEnd", Value: period.End},
			{Key: "status", Value: "pending"},
			{Key: "credits", Value: credits},
			{Key: "externalId", Value: externalID},
			{Key: "updatedAt", Value: now},
			{Key: "completedAt", Value: nil},
		}},
		{Key: "updated_at", Value: now},
	}}}
	return s.modified(ctx, filter, update)
}

func (s *store) CompleteZero(ctx context.Context, user User, externalID string, now time.Time) error {
	filter := bson.D{
		{Key: "_id", Value: user.ID},
		{Key: "plan_tier", Value: "free"},
		{Key: "free_credit_reset.externalId", Value: externalID},
		{Key: "free_credit_reset.status", Value: "pending"},
	}
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "free_credit_reset.status", Value: "completed"},
		{Key: "free_credit_reset.updatedAt", Value: now},
		{Key: "free_credit_reset.completedAt", Value: now},
		{Key: "updated_at", Value: now},
	}}}
	_, err := s.coll.UpdateOne(ctx, filter, update)
	return err
}

func (s *store) ExistsPendingGrant(ctx context.Context, user User, externalID string) (bool, error) {
	filter := bson.D{
		{Key: "_id", Value: user.ID},
		{Key: "plan_tier", Value: "free"},
		{Key: "polar_sh_customer_id", Value: user.PolarCustomerID},
		{Key: "free_credit_reset.externalId", Value: externalID},
		{Key: "free_credit_reset.status", Value: "pending"},
	}
	err := s.coll.FindOne(ctx, filter, options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}})).Err()
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *store) CompleteGrant(ctx context.Context, user User, externalID string, at time.Time) (bool, error) {
	filter := bson.D{
		{Key: "_id", Value: user.ID},
		{Key: "free_credit_reset.externalId", Value: externalID},
		{Key: "free_credit_reset.status", Value: "pending"},
	}
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "free_credit_reset.status", Value: "completed"},
		{Key: "free_credit_reset.updatedAt", Value: at},
		{Key: "free_credit_reset.completedAt", Value: at},
		{Key: "updated_at", Value: at},
	}}}
	return s.modified(ctx, filter, update)
}

func (s *store) modified(ctx context.Context, filter, update bson.D) (bool, error) {
	result, err := s.coll.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount == 1, nil
}

func (s *store) ReadFreeResetUsage(ctx context.Context, input billing.FreeResetUsageInput, now time.Time) (int64, error) {
	return s.polar.ReadFreeResetUsage(ctx, input, now)
}

func (s *store) GrantCredits(ctx context.Context, request GrantRequest) GrantResult {
	if s.env == nil || s.env.Polar == nil {
		return GrantResult{Error: true, Message: "Polar client is not configured"}
	}
	granter, ok := s.env.Polar.(grantAIUsageClient)
	if !ok {
		return GrantResult{Error: true, Message: "Polar grant client is not configured"}
	}
	delivery, err := granter.GrantAIUsage(ctx, polarintegration.AIGrant{
		CustomerID: request.CustomerID,
		ChannelID:  request.ChannelID,
		Credits:    request.Credits,
		Reason:     request.Reason,
		ExternalID: request.ExternalID,
		AdminLogin: request.AdminLogin,
		Source:     request.Source,
	})
	if err != nil {
		return GrantResult{Error: true, Message: err.Error()}
	}
	if !delivery.Recorded {
		message := delivery.Message
		if message == "" {
			message = "PolarSH grant credits ingest incomplete"
		}
		return GrantResult{Error: true, Message: message}
	}
	return GrantResult{}
}

func (s *store) ClearCreditsCache(ctx context.Context, channelID string) error {
	if s.cache == nil {
		return errors.New("cache client is not configured")
	}
	keys := []string{
		"twitch:" + channelID + ":ai:credits",
		"twitch:" + channelID + ":ai:exhaust",
		channelID + ":ai:exhaust",
	}
	return s.cache.Del(ctx, keys...).Err()
}

func (s *store) Acquire(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redisadapter.AcquireLease(ctx, s.cache, key, token, ttl)
}

func (s *store) Renew(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redisadapter.RenewLease(ctx, s.cache, key, token, ttl)
}

func (s *store) Release(ctx context.Context, key, token string) error {
	return redisadapter.ReleaseLease(ctx, s.cache, key, token)
}

func (s *store) Now() time.Time {
	return platform.Now(s.env)
}

func (s *store) After(d time.Duration) <-chan time.Time {
	return platform.ClockOf(s.env).After(d)
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any) {
	if s.env == nil || s.env.Log == nil {
		return
	}
	destination := platform.LogDestinationConsole
	if level == platform.LogLevelError {
		destination = platform.LogDestinationBoth
	}
	_ = s.env.Log.Log(ctx, level, prefix, message, fields, platform.LogOptions{Destination: destination})
}

func userFromDoc(raw bson.M) User {
	user := User{
		ID:              doc.Get(raw, "_id"),
		PolarCustomerID: doc.String(raw, "polar_sh_customer_id"),
		CreatedAt:       doc.Time(raw, "created_at"),
	}
	for _, item := range doc.Array(raw, "accounts") {
		user.Accounts = append(user.Accounts, Account{
			Type: doc.String(item, "type"),
			ID:   doc.String(item, "id"),
		})
	}
	if reset := parseFreeResetRecord(doc.Get(raw, "free_credit_reset")); reset != nil {
		user.FreeCreditReset = reset
	}
	return user
}
