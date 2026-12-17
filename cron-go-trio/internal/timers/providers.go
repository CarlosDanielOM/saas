package timers

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoStore struct{ env *core.Env }

var errStorage = errors.New("Availability storage unavailable")
var errUnsupportedReward = errors.New("Only Twitch redemptions are supported")

func (m mongoStore) find(ctx context.Context, a adapter, filter bson.M, limit int64, projection bson.M) ([]bson.M, error) {
	db, err := m.env.Mongo.Database(ctx, "Availability")
	if err != nil {
		return nil, errStorage
	}
	opts := options.Find().SetLimit(limit)
	if projection != nil {
		opts.SetProjection(projection)
	}
	cur, err := db.Collection(a.collection).Find(ctx, filter, opts)
	if err != nil {
		return nil, errStorage
	}
	var rows []bson.M
	if cur.All(ctx, &rows) != nil {
		return nil, errStorage
	}
	return rows, nil
}

func (m mongoStore) update(ctx context.Context, a adapter, filter, update bson.M) (bool, error) {
	db, err := m.env.Mongo.Database(ctx, "Availability")
	if err != nil {
		return false, errStorage
	}
	result, err := db.Collection(a.collection).UpdateOne(ctx, filter, update)
	if err != nil {
		return false, errStorage
	}
	return result.MatchedCount > 0, nil
}

type rewardClient interface {
	StreamerCredential(context.Context, string, twitch.Secret) (twitch.Credential, error)
	Helix(context.Context, twitch.Credential, twitch.Request) (*twitch.Response, error)
}

type publisher struct {
	env *core.Env
	tw  rewardClient
}

func (p publisher) publish(ctx context.Context, a adapter, row bson.M) error {
	channel := doc.String(row, "channelID")
	if a.kind == "command" {
		cache, err := p.env.Redis.Client(ctx, "Availability")
		if err != nil || cache.Del(ctx, channel+":commands:"+doc.String(row, "cmd")).Err() != nil {
			return errors.New("Command cache unavailable")
		}
		return nil
	}
	if doc.String(row, "createdFor") != "twitch" {
		return errUnsupportedReward
	}
	cred, err := p.tw.StreamerCredential(ctx, channel, "")
	if err != nil {
		var auth *twitch.AuthError
		if errors.As(err, &auth) {
			return errors.New(auth.Message)
		}
		return errors.New("Twitch authorization unavailable")
	}
	enabled := doc.Bool(row, a.enabled)
	resp, err := p.tw.Helix(ctx, cred, twitch.Request{
		Method: http.MethodPatch, Path: "channel_points/custom_rewards",
		Query: url.Values{"broadcaster_id": {channel}, "id": {doc.String(row, "rewardID")}},
		JSON:  map[string]bool{"is_enabled": enabled}, Timeout: 15 * time.Second,
	})
	if err != nil {
		return errors.New("Twitch reward update unavailable")
	}
	var result struct {
		Error   any
		Message string
		Data    []struct {
			Enabled *bool `json:"is_enabled"`
		}
	}
	if resp.Decode(&result) != nil {
		return errors.New("Invalid Twitch reward response")
	}
	if !resp.OK() || doc.Truthy(result.Error) {
		if result.Message != "" {
			return errors.New(result.Message)
		}
		return errors.New("Twitch rejected the reward update")
	}
	if len(result.Data) == 0 || result.Data[0].Enabled == nil || *result.Data[0].Enabled != enabled {
		return errors.New("Twitch did not confirm the reward state")
	}
	return nil
}
