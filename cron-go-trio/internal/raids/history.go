package raids

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	histories = "raid_analytics_histories"
	summaries = "raid_analytics_summaries"
)

func historyRow(event domain.Event, now time.Time) (string, M, error) {
	if event.Source != "twitch-eventsub" || event.ChannelID == "" || !event.ExpiresAt.After(now) {
		return "", nil, nil
	}
	direction, prefix := "incoming", "from_broadcaster_user_"
	switch event.Type {
	case "channel.raid.sent":
		direction, prefix = "outgoing", "to_broadcaster_user_"
	case "channel.raid.received":
	default:
		return "", nil, nil
	}
	raw := doc.Map(event.Payload, "event")
	peer := textValue(raw[prefix+"id"])
	value, present := raw["viewers"]
	viewers := doc.Number(value)
	if peer == "" || !present || !doc.IsFinite(viewers) {
		return "", nil, errors.New("Invalid raid history payload")
	}
	sum := sha256.Sum256([]byte(event.ChannelID + ":" + event.EventKey))
	return hex.EncodeToString(sum[:]), M{
		"channelID": event.ChannelID, "direction": direction, "peerID": peer,
		"peerLogin": doc.LimitRunes(textValue(raw[prefix+"login"]), 64), "peerName": doc.LimitRunes(textValue(raw[prefix+"name"]), 64),
		"viewers": doc.NumberValue(math.Max(0, viewers)), "occurredAt": event.OccurredAt, "expiresAt": event.ExpiresAt,
		"followsAfter": nil, "followsComputedAt": nil,
	}, nil
}

// Replays must still queue the channel. The first attempt may have committed
// its history row but failed before scheduling the projection.
func History(ctx context.Context, env *core.Env, event domain.Event) error {
	id, row, err := historyRow(event, env.Clock.Now())
	if err != nil || row == nil {
		return err
	}
	db, err := env.Mongo.Database(ctx, "raid-history-v1")
	if err != nil {
		return err
	}
	return persistHistory(func() error { return insert(ctx, journal(db, histories), id, row) }, func() error {
		now := env.Clock.Now()
		return upsert(ctx, db.Collection(summaries), event.ChannelID, M{
			"$set":         M{"dirtyAt": now, "nextRefreshAt": now},
			"$setOnInsert": M{"leaseUntil": epoch, "error": false, "rustPending": false},
		})
	})
}

func persistHistory(save, schedule func() error) error {
	if err := save(); err != nil && !mongo.IsDuplicateKeyError(err) {
		return err
	}
	return schedule()
}
