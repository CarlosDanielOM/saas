package streamevents

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/streams"
)

// operationsBackend adapts *streams.Backend to the concrete
// streams.OperationsDependencies contract, adding the authoritative account
// auth-skip lookup. Channel editor reconciliation delegates to the shared
// Backend so both stream workers use the same Helix options/retry boundary.
type operationsBackend struct {
	*streams.Backend
	env *platform.Env
}

func (o *operationsBackend) Now() time.Time {
	if o != nil && o.env != nil && o.env.Clock != nil {
		return o.env.Clock.Now()
	}
	return time.Now()
}

// GetAuthSkipReason reads authoritative account flags directly from Mongo
// (bypassing the account cache) exactly as getDependencies does in
// stream_operations_events.ts.
func (o *operationsBackend) GetAuthSkipReason(ctx context.Context, channelID string) (string, bool, error) {
	if o == nil || o.env == nil || o.env.Mongo == nil {
		return "", false, errors.New("Twitch account lookup unavailable")
	}
	ctx = handlerContext(ctx)
	db, err := o.env.Mongo.Database(ctx, callerName)
	if err != nil {
		return "", false, err
	}
	if db == nil {
		return "", false, errors.New("Twitch account lookup unavailable")
	}
	var document bson.M
	err = db.Collection("users").FindOne(ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}},
		options.FindOne().SetProjection(bson.M{
			"accounts.type":            1,
			"accounts.id":              1,
			"accounts.actived":         1,
			"accounts.has_permissions": 1,
		})).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return authSkipReasonFromDocument(nil, channelID)
	}
	if err != nil {
		return "", false, err
	}
	return authSkipReasonFromDocument(document, channelID)
}

func authSkipReasonFromDocument(document bson.M, channelID string) (string, bool, error) {
	if document != nil {
		for _, item := range doc.Array(document, "accounts") {
			account := doc.Map(item)
			if account == nil {
				continue
			}
			if doc.String(account, "type") != "twitch" || doc.String(account, "id") != channelID {
				continue
			}
			if value, ok := doc.Get(account, "actived").(bool); ok && !value {
				return "account_deactivated", true, nil
			}
			if value, ok := doc.Get(account, "has_permissions").(bool); ok && !value {
				return "permissions_disabled", true, nil
			}
			return "", false, nil
		}
	}
	return "", false, fmt.Errorf("Twitch account %s not found", channelID)
}

func (o *operationsBackend) GetChannelEditors(ctx context.Context, channelID string, cache bool) (streams.OperationResult, error) {
	if o == nil || o.env == nil || o.env.Twitch == nil || o.Backend == nil {
		return streams.OperationResult{Error: true, Message: "Twitch editor lookup unavailable", Type: "transient"}, nil
	}
	return o.Backend.GetChannelEditors(ctx, channelID, cache)
}

var _ streams.OperationsDependencies = (*operationsBackend)(nil)
