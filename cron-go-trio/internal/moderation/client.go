package moderation

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type ledger interface {
	Exhausted(context.Context, string) (bool, error)
	GetCredits(context.Context, billing.User, string, bool) (billing.Credits, error)
	Ingest(context.Context, billing.Usage) (billing.Result, error)
	BrandBannerEligible(context.Context, string) bool
}

type Client struct {
	env     *core.Env
	db      *mongo.Database
	billing ledger
}

func New(env *core.Env, db *mongo.Database) *Client {
	return &Client{env: env, db: db, billing: billing.New(env)}
}

func (c *Client) now() time.Time               { return doc.JSTime(c.env.Clock.Now()) }
func (c *Client) decisions() *mongo.Collection { return c.db.Collection("moderation_decisions") }
func (c *Client) jobs() *mongo.Collection      { return c.db.Collection("moderation_variation_jobs") }
func (c *Client) cache() *mongo.Collection     { return c.db.Collection("moderation_variation_caches") }

func decode(row *mongo.SingleResult) (bson.D, error) {
	var d bson.D
	err := row.Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return d, err
}

func (c *Client) owner(ctx context.Context, channel string) (bson.D, error) {
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channel}}}
	projection := bson.M{"plan_tier": 1, "polar_sh_customer_id": 1, "accounts.type": 1, "accounts.id": 1, "accounts.name": 1}
	return decode(c.db.Collection("users").FindOne(ctx, filter, options.FindOne().SetProjection(projection)))
}

func (c *Client) claim(ctx context.Context, collection *mongo.Collection) (bson.D, error) {
	return decode(collection.FindOneAndUpdate(ctx,
		bson.M{"state": "pending", "deadline": bson.M{"$gt": c.now()}},
		bson.M{"$set": bson.M{"state": "processing"}},
		options.FindOneAndUpdate().SetSort(bson.D{{Key: "createdAt", Value: 1}}).SetReturnDocument(options.After)))
}

func (c *Client) expire(ctx context.Context, collection *mongo.Collection, states []string, fields bson.M) error {
	_, err := c.expireCount(ctx, collection, states, fields)
	return err
}

func (c *Client) expireCount(ctx context.Context, collection *mongo.Collection, states []string, fields bson.M) (int64, error) {
	res, err := collection.UpdateMany(ctx, bson.M{"state": bson.M{"$in": states}, "deadline": bson.M{"$lte": c.now()}}, bson.M{"$set": fields})
	if err != nil || res == nil {
		return 0, err
	}
	return res.ModifiedCount, nil
}
