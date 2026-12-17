package ast

import (
	"context"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type defaultAccountLookup struct {
	env *platform.Env
}

// NewDefaultAccountLookup resolves channel accounts through the platform
// cache hash (accounts:twitch:<id>:data) and Mongo users fallback.
func NewDefaultAccountLookup(env *platform.Env) AccountLookup {
	return &defaultAccountLookup{env: env}
}

func (l *defaultAccountLookup) GetTwitchAccount(ctx context.Context, channelID string) (*AccountInfo, error) {
	if l == nil || l.env == nil || channelID == "" {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if l.env.Cache != nil {
		client, err := l.env.Cache.Client(ctx, "ASTAccount")
		if err == nil && client != nil {
			values, err := client.HGetAll(ctx, "accounts:twitch:"+channelID+":data").Result()
			if err == nil && values != nil && values["id"] != "" {
				return &AccountInfo{
					ID:       values["id"],
					Name:     values["name"],
					PlanTier: normalizePlan(Plan(values["plan_tier"])),
				}, nil
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if l.env.Mongo == nil {
		return nil, nil
	}
	database, err := l.env.Mongo.Database(ctx, "ASTAccount")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	var user struct {
		PlanTier string `bson:"plan_tier"`
		Accounts []struct {
			ID   string `bson:"id"`
			Name string `bson:"name"`
			Type string `bson:"type"`
		} `bson:"accounts"`
	}
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"id": channelID, "type": "twitch"}}}
	if err := database.Collection("users").FindOne(ctx, filter).Decode(&user); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if strings.Contains(err.Error(), "no documents") {
			return nil, nil
		}
		return nil, err
	}
	for _, account := range user.Accounts {
		if account.Type == "twitch" && account.ID == channelID {
			return &AccountInfo{
				ID:       account.ID,
				Name:     account.Name,
				PlanTier: normalizePlan(Plan(user.PlanTier)),
			}, nil
		}
	}
	return nil, nil
}
