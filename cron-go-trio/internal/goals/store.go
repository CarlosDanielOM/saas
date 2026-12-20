// Package goals projects journal events and settles goal transitions. The job
// supplies action delivery so that AST functions can also journal contributions.
package goals

import (
	"context"
	"errors"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/widgetfeed"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type collection interface {
	Find(context.Context, any, ...options.Lister[options.FindOptions]) (*mongo.Cursor, error)
	FindOne(context.Context, any, ...options.Lister[options.FindOneOptions]) *mongo.SingleResult
	FindOneAndUpdate(context.Context, any, any, ...options.Lister[options.FindOneAndUpdateOptions]) *mongo.SingleResult
	InsertOne(context.Context, any, ...options.Lister[options.InsertOneOptions]) (*mongo.InsertOneResult, error)
	UpdateOne(context.Context, any, any, ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error)
	Aggregate(context.Context, any, ...options.Lister[options.AggregateOptions]) (*mongo.Cursor, error)
	CountDocuments(context.Context, any, ...options.Lister[options.CountOptions]) (int64, error)
}

type store struct {
	env                                                                              *core.Env
	sets, contributions, receipts, live, events, subs, users, follows, subscriptions collection
}

func durable(db *mongo.Database, name string) *mongo.Collection {
	journal := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal}))
}

func open(db *mongo.Database, env *core.Env) *store {
	return &store{
		env: env, sets: durable(db, "channel_goals"), contributions: durable(db, "goal_contributions"),
		receipts: durable(db, "goal_custom_receipts"), live: db.Collection("overlay_interactions"),
		events: durable(db, "domain_events"), subs: db.Collection("eventsubs"), users: db.Collection("users"),
		follows: db.Collection("follow_relationship_ledgers"), subscriptions: db.Collection("stream_subscription_ledgers"),
	}
}

type Action struct {
	Type    string
	Text    string
	ArmedAt int64 `bson:"armedAt"`
}
type actions struct {
	Completion, Failure *Action
}

func (a actions) selectFor(phase string) *Action {
	if phase == "completed" {
		return a.Completion
	}
	return a.Failure
}

type rule struct {
	Type    string
	Actions actions `bson:",inline"`
}
type goal struct {
	ID, Mode, Metric string
	Target           int64
	StartsAt         int64  `bson:"startsAt"`
	CreatedAt        int64  `bson:"createdAt"`
	EndsAt           int64  `bson:"endsAt"`
	WindowSeconds    int64  `bson:"windowSeconds"`
	TimeZone         string `bson:"timeZone"`
	Currency         bson.M
	Actions          actions
}
type outcome struct {
	Phase        string
	Sequence     int64
	At           int64
	ActionStatus string `bson:"actionStatus"`
}
type state struct {
	ID             string `bson:"_id"`
	Revision       int
	Goals          []goal
	Outcomes       map[string]outcome
	MonthlyCursors map[string]string `bson:"monthlyCursors"`
	TwitchActions  []rule            `bson:"twitchActions"`
}

func (s *store) state(ctx context.Context, channel string, opts ...options.Lister[options.FindOneOptions]) (state, error) {
	var current state
	err := s.sets.FindOne(ctx, bson.M{"_id": channel}, opts...).Decode(&current)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return state{}, nil
	}
	return current, err
}

// Goal actions use the current dashboard plan, including changes made since
// claiming the transition. Do not query Polar or fall back to a cached tier.
func (s *store) plan(ctx context.Context, channel string) (string, error) {
	var user billing.User
	err := s.users.FindOne(ctx, bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channel}}},
		options.FindOne().SetProjection(bson.M{"plan_tier": 1})).Decode(&user)
	if err != nil {
		return "", err
	}
	if user.PlanTier == billing.Pro || user.PlanTier == billing.Premium {
		return user.PlanTier, nil
	}
	return billing.Free, nil
}

func number(n int64) any { return doc.NumberValue(float64(n)) }

func (s *store) refresh(ctx context.Context, channel string) {
	if s.env.Redis != nil {
		widgetfeed.RequestRefresh(ctx, widgetfeed.Redis(s.env.Redis, "goals"), channel, s.env.Clock.Now().UnixMilli())
	}
}
