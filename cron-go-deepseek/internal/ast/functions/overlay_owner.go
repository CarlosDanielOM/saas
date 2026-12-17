package functions

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// overlayFindLinkedOwner mirrors the baseline users lookup:
// Users.findOne({ accounts: { $elemMatch: { type: platform, id: broadcasterId } } })
// then accounts.find(account => account.type === 'twitch')?.id.
func overlayFindLinkedOwner(ctx context.Context, env *platform.Env, platformName, broadcasterID string) (bool, string, error) {
	database, err := openMongoDatabase(ctx, env, "overlay-control", "overlay: mongo unavailable", "overlay: mongo database unavailable")
	if err != nil {
		return false, "", err
	}
	var raw bson.M
	err = database.Collection("users").FindOne(ctx, bson.M{
		"accounts": bson.M{
			"$elemMatch": bson.M{
				"type": platformName,
				"id":   broadcasterID,
			},
		},
	}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	linkedTwitchID := ""
	for _, item := range doc.Array(raw, "accounts") {
		account := doc.Map(item)
		if account == nil {
			continue
		}
		if doc.String(account, "type") == "twitch" {
			linkedTwitchID = doc.String(account, "id")
			break
		}
	}
	return true, linkedTwitchID, nil
}
