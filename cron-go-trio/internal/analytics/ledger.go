package analytics

import (
	"context"
	"errors"
	"strings"
	"time"

	"dimacron/internal/activity"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const ledgerKeyHistory = 10000

// LedgerStart is recordSubscriptionLedgerStart's input. Tier nil is undefined.
type LedgerStart struct {
	StreamerID, StreamerLogin, StreamerName, UserID, UserLogin, UserName, EventKey string
	Tier                                                                           *string
	IsGift                                                                         bool
	SubbedAt                                                                       time.Time
}

// LedgerEnd is recordSubscriptionLedgerEnd's input.
type LedgerEnd struct {
	StreamerID, UserID, EventKey string
	EndedAt                      time.Time
}

type ledgerDoc struct {
	ID          bson.ObjectID `bson:"_id"`
	Status      string        `bson:"status"`
	LastEventAt time.Time     `bson:"last_event_at"`
}

func (s *Service) ledger(ctx context.Context) (*mongo.Collection, error) {
	db, err := s.env.Mongo.Database(ctx, "stream-analytics")
	if err != nil {
		return nil, err
	}
	return db.Collection(activity.CollLedger), nil
}

func ledgerApplied(ctx context.Context, c *mongo.Collection, key string) (bool, error) {
	return activity.Exists(ctx, c, bson.D{{Key: "applied_event_keys", Value: key}}, 0)
}

func latestLedger(ctx context.Context, c *mongo.Collection, streamerID, userID string) (*ledgerDoc, error) {
	var doc ledgerDoc
	err := c.FindOne(ctx, bson.D{{Key: "platform", Value: "twitch"}, {Key: "streamer_id", Value: streamerID}, {Key: "user_id", Value: userID}},
		options.FindOne().SetSort(bson.D{{Key: "last_event_at", Value: -1}}).
			SetProjection(bson.D{{Key: "_id", Value: 1}, {Key: "status", Value: 1}, {Key: "last_event_at", Value: 1}})).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &doc, err
}

func keyedLedgerUpdate(id bson.ObjectID, at time.Time, key string, set bson.D) (bson.D, bson.D) {
	filter := bson.D{{Key: "_id", Value: id}, {Key: "last_event_at", Value: bson.D{{Key: "$lte", Value: at}}}}
	update := bson.D{{Key: "$set", Value: set}}
	if key != "" {
		filter = append(filter, bson.E{Key: "applied_event_keys", Value: bson.D{{Key: "$ne", Value: key}}})
		update = append(update, bson.E{Key: "$push", Value: bson.D{{Key: "applied_event_keys", Value: bson.D{
			{Key: "$each", Value: bson.A{key}}, {Key: "$slice", Value: int32(-ledgerKeyHistory)}}}}})
	}
	return filter, update
}

// eventKeyField is `event_key: input.eventKey || undefined`; Mongoose drops undefined.
func eventKeyField(key string) bson.D {
	if key == "" {
		return nil
	}
	return bson.D{{Key: "event_key", Value: key}}
}

func (s *Service) insertLedger(ctx context.Context, c *mongo.Collection, doc bson.D, key string) error {
	now := s.now()
	keys := bson.A{}
	if key != "" {
		keys = append(keys, key)
	}
	doc = append(doc, eventKeyField(key)...)
	doc = append(doc, bson.E{Key: "applied_event_keys", Value: keys}, bson.E{Key: "_id", Value: bson.NewObjectID()},
		bson.E{Key: "created_at", Value: now}, bson.E{Key: "updated_at", Value: now}, bson.E{Key: "__v", Value: int32(0)})
	_, err := c.InsertOne(ctx, doc)
	return err
}

// ledgerFailure keeps the source's duplicate handling: a duplicate of an
// already-applied keyed event is success.
func (s *Service) ledgerFailure(ctx context.Context, c *mongo.Collection, function, key string, err error) error {
	if key != "" && activity.DuplicateKey(err) {
		if ok, lookupErr := ledgerApplied(ctx, c, key); lookupErr == nil && ok {
			return nil
		} else if lookupErr != nil {
			return lookupErr
		}
	}
	s.logError(function, nil)
	return err
}

// RecordSubscriptionLedgerStart records an active subscription, ignoring
// events older than the newest known one.
func (s *Service) RecordSubscriptionLedgerStart(ctx context.Context, in LedgerStart) error {
	streamerID, userID := strings.TrimSpace(in.StreamerID), strings.TrimSpace(in.UserID)
	if streamerID == "" || userID == "" {
		return nil
	}
	tierRaw := ""
	if in.Tier != nil {
		tierRaw = strings.ToLower(strings.TrimSpace(*in.Tier))
	}
	eventAt := in.SubbedAt
	if eventAt.IsZero() {
		eventAt = s.now()
	}
	eventAt = activity.Millis(eventAt)
	c, err := s.ledger(ctx)
	if err != nil {
		return err
	}
	err = func() error {
		if in.EventKey != "" {
			if done, err := ledgerApplied(ctx, c, in.EventKey); err != nil || done {
				return err
			}
		}
		latest, err := latestLedger(ctx, c, streamerID, userID)
		if err != nil {
			return err
		}
		if latest != nil && latest.LastEventAt.After(eventAt) {
			return nil
		}
		if latest != nil && latest.Status == "ended" && !latest.LastEventAt.Before(eventAt) {
			return nil
		}
		var active ledgerDoc
		err = c.FindOne(ctx, bson.D{{Key: "platform", Value: "twitch"}, {Key: "streamer_id", Value: streamerID}, {Key: "user_id", Value: userID},
			{Key: "status", Value: "active"}}, options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}})).Decode(&active)
		if err == nil {
			set := bson.D{{Key: "streamer_login", Value: strings.TrimSpace(in.StreamerLogin)}, {Key: "streamer_name", Value: strings.TrimSpace(in.StreamerName)},
				{Key: "user_login", Value: strings.TrimSpace(in.UserLogin)}, {Key: "user_name", Value: strings.TrimSpace(in.UserName)},
				{Key: "sub_tier_raw", Value: tierRaw}, {Key: "sub_tier_normalized", Value: normalizeSubTier(tierRaw)}, {Key: "is_gift", Value: in.IsGift},
				{Key: "last_event_at", Value: eventAt}, {Key: "ended_at", Value: nil}, {Key: "status", Value: "active"}}
			set = append(set, eventKeyField(in.EventKey)...)
			filter, update := keyedLedgerUpdate(active.ID, eventAt, in.EventKey, s.updated(set))
			_, err = c.UpdateOne(ctx, filter, update)
			return err
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return err
		}
		return s.insertLedger(ctx, c, bson.D{{Key: "platform", Value: "twitch"}, {Key: "streamer_id", Value: streamerID},
			{Key: "streamer_login", Value: strings.TrimSpace(in.StreamerLogin)}, {Key: "streamer_name", Value: strings.TrimSpace(in.StreamerName)},
			{Key: "user_id", Value: userID}, {Key: "user_login", Value: strings.TrimSpace(in.UserLogin)}, {Key: "user_name", Value: strings.TrimSpace(in.UserName)},
			{Key: "sub_tier_raw", Value: tierRaw}, {Key: "sub_tier_normalized", Value: normalizeSubTier(tierRaw)}, {Key: "is_gift", Value: in.IsGift},
			{Key: "status", Value: "active"}, {Key: "subbed_at", Value: eventAt}, {Key: "ended_at", Value: nil}, {Key: "last_event_at", Value: eventAt}}, in.EventKey)
	}()
	if err != nil {
		return s.ledgerFailure(ctx, c, "recordSubscriptionLedgerStart", in.EventKey, err)
	}
	return nil
}

// RecordSubscriptionLedgerEnd ends the newest subscription record.
func (s *Service) RecordSubscriptionLedgerEnd(ctx context.Context, in LedgerEnd) error {
	streamerID, userID := strings.TrimSpace(in.StreamerID), strings.TrimSpace(in.UserID)
	if streamerID == "" || userID == "" {
		return nil
	}
	endedAt := in.EndedAt
	if endedAt.IsZero() {
		endedAt = s.now()
	}
	endedAt = activity.Millis(endedAt)
	c, err := s.ledger(ctx)
	if err != nil {
		return err
	}
	err = func() error {
		if in.EventKey != "" {
			if done, err := ledgerApplied(ctx, c, in.EventKey); err != nil || done {
				return err
			}
		}
		latest, err := latestLedger(ctx, c, streamerID, userID)
		if err != nil {
			return err
		}
		if latest != nil && latest.Status == "active" {
			if latest.LastEventAt.After(endedAt) {
				return nil
			}
			set := append(bson.D{{Key: "status", Value: "ended"}, {Key: "ended_at", Value: endedAt}, {Key: "last_event_at", Value: endedAt}}, eventKeyField(in.EventKey)...)
			filter, update := keyedLedgerUpdate(latest.ID, endedAt, in.EventKey, s.updated(set))
			_, err = c.UpdateOne(ctx, filter, update)
			return err
		}
		if latest != nil && latest.Status == "ended" {
			if !latest.LastEventAt.Before(endedAt) {
				return nil
			}
			set := append(bson.D{{Key: "ended_at", Value: endedAt}, {Key: "last_event_at", Value: endedAt}}, eventKeyField(in.EventKey)...)
			filter, update := keyedLedgerUpdate(latest.ID, endedAt, in.EventKey, s.updated(set))
			_, err = c.UpdateOne(ctx, filter, update)
			return err
		}
		return s.insertLedger(ctx, c, bson.D{{Key: "platform", Value: "twitch"}, {Key: "streamer_id", Value: streamerID},
			{Key: "streamer_login", Value: ""}, {Key: "streamer_name", Value: ""}, {Key: "user_id", Value: userID}, {Key: "user_login", Value: ""},
			{Key: "user_name", Value: ""}, {Key: "sub_tier_raw", Value: ""}, {Key: "sub_tier_normalized", Value: "unknown"}, {Key: "is_gift", Value: false},
			{Key: "status", Value: "ended"}, {Key: "subbed_at", Value: endedAt}, {Key: "ended_at", Value: endedAt}, {Key: "last_event_at", Value: endedAt}}, in.EventKey)
	}()
	if err != nil {
		return s.ledgerFailure(ctx, c, "recordSubscriptionLedgerEnd", in.EventKey, err)
	}
	return nil
}
