package clips

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type repository interface {
	lookup(context.Context, string) (bson.M, error)
	user(context.Context, string) (bson.M, error)
	insert(context.Context, bson.M) error
	update(context.Context, bson.M, bson.M, bool) error
	fail(context.Context, bson.M, bson.M) (bson.M, error)
	analyzed(context.Context, string, time.Time) error
}
type mongoRepo struct{ db *mongo.Database }

func (r mongoRepo) records() *mongo.Collection { return r.db.Collection("cliprecommendations") }
func one(result *mongo.SingleResult) (bson.M, error) {
	var rec bson.M
	err := result.Decode(&rec)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return rec, err
}
func (r mongoRepo) lookup(ctx context.Context, key string) (bson.M, error) {
	return one(r.records().FindOne(ctx, bson.M{"queueJobID": key}))
}
func (r mongoRepo) user(ctx context.Context, channel string) (bson.M, error) {
	return one(r.db.Collection("users").FindOne(ctx, bson.M{"accounts": bson.M{"$elemMatch": bson.M{"id": channel, "type": "twitch"}}},
		options.FindOne().SetProjection(bson.M{"email": 1, "name": 1, "language": 1, "accounts.id": 1, "accounts.type": 1, "accounts.name": 1, "accounts.email": 1, "polar_sh_customer_id": 1, "plan_tier": 1, "plan_tier_until": 1, "polar_plan_event_at": 1, "polar_plan_event_key": 1})))
}
func (r mongoRepo) insert(ctx context.Context, rec bson.M) error {
	_, err := r.records().InsertOne(ctx, rec)
	return err
}
func (r mongoRepo) update(ctx context.Context, filter, set bson.M, reset bool) error {
	change := bson.M{"$set": set}
	if reset {
		change["$unset"] = bson.M{"notificationPayload": 1}
	}
	if _, replaced := set["candidates"]; replaced {
		change["$inc"] = bson.M{"__v": 1}
	}
	res, err := r.records().UpdateOne(ctx, filter, change)
	if err == nil && res.MatchedCount != 1 {
		return errors.New("clip recommendation state changed")
	}
	return err
}
func (r mongoRepo) fail(ctx context.Context, filter, set bson.M) (bson.M, error) {
	return one(r.records().FindOneAndUpdate(ctx, filter, bson.M{"$set": set}, options.FindOneAndUpdate().SetReturnDocument(options.After)))
}
func (r mongoRepo) analyzed(ctx context.Context, channel string, now time.Time) error {
	_, err := r.db.Collection("cliprecommendationconfigs").UpdateOne(ctx, bson.M{"channelID": channel}, bson.M{
		"$set":         bson.M{"lastAnalyzedAt": now, "updated_at": now},
		"$setOnInsert": bson.M{"autoAnalyzeEnabled": false, "created_at": now, "__v": 0}}, options.UpdateOne().SetUpsert(true))
	return err
}

func (f *flow) id() string     { return shared.ObjectIDString(f.rec["_id"]) }
func (f *flow) now() time.Time { return doc.JSTime(f.env.Clock.Now()) }
func (f *flow) initial() bson.M {
	data := f.job.Data
	source := doc.Trimmed(data, "originalSource")
	if source == "" {
		source = doc.Trimmed(data, "source")
	}
	if source != "stream_offline" {
		source = "manual"
	}
	// The logo banner discount was snapshotted when the streamer queued it;
	// never for analyses queued when a stream ended.
	eligible := source == "manual" && doc.Bool(data, "brandBannerEligible")
	minutes := max(1, ceilMinutes(f.minutes))
	return bson.M{
		"channel": doc.Trimmed(data, "channel"), "channelID": f.channel, "sessionID": doc.Trimmed(data, "sessionID"), "streamID": doc.Trimmed(data, "streamID"),
		"vodID": f.vodID, "vodUrl": f.vodURL, "source": source, "requestedBy": doc.TrimSpace(f.job.RequestedBy), "modelID": modelID,
		"vodDurationMinutes": doc.NumberValue(minutes), "costCredits": doc.NumberValue(2750 + max(0, minutes-60)*50), "brandBannerEligible": eligible,
		"status": "pending", "errorMessage": "", "billingStatus": "pending", "chargeError": "", "chargedAt": nil, "analysisCompletedAt": nil,
		"billingAttemptCount": 0, "billingLastAttemptAt": nil, "billingNextRetryAt": nil, "startedAt": nil, "completedAt": nil,
		"candidates": bson.A{}, "candidateCount": 0, "approvedCount": 0, "notificationStatus": "pending", "notificationError": "",
		"notificationLastAttemptAt": nil, "notificationNextRetryAt": nil, "notifiedAt": nil, "previewCleanupPending": false,
		"previewCleanupError": "", "previewCleanupNextRetryAt": nil,
	}
}
func (f *flow) create(ctx context.Context, fields bson.M) error {
	now := f.now()
	fields["created_at"], fields["updated_at"], fields["__v"] = now, now, 0
	fields["_id"] = bson.NewObjectID()
	if f.key != "" {
		fields["queueJobID"] = f.key
	}
	if err := f.store.insert(ctx, fields); err != nil {
		return err
	}
	f.rec = fields
	return nil
}
func (f *flow) incomplete() bson.M {
	return bson.M{"_id": f.rec["_id"], "analysisCompletedAt": nil, "billingStatus": bson.M{"$ne": "charged"}}
}
func (f *flow) save(ctx context.Context, set bson.M) error {
	if err := f.active(ctx); err != nil {
		return err
	}
	filter := f.incomplete()
	if f.completed {
		filter = bson.M{"_id": f.rec["_id"], "analysisCompletedAt": bson.M{"$ne": nil}}
		if f.rec["billingStatus"] == "charged" {
			filter["billingStatus"] = "charged"
			if f.rec["notificationStatus"] == "not_required" && set["notificationStatus"] != "failed" {
				// Legacy documents defaulted to not_required before billing recovery.
				filter["notificationStatus"] = "not_required"
			} else {
				filter["notificationStatus"] = bson.M{"$nin": bson.A{"sent", "not_required"}}
			}
		} else {
			filter["billingStatus"] = bson.M{"$ne": "charged"}
		}
	}
	reset := set["status"] == "pending"
	set["updated_at"] = f.now()
	if err := f.store.update(ctx, filter, set, reset); err != nil {
		return err
	}
	for k, v := range set {
		f.rec[k] = v
	}
	if reset {
		delete(f.rec, "notificationPayload")
	}
	return nil
}

// EnsureIndexes also protects a fresh database where the API has not yet
// initialized the two Mongoose uniqueness constraints.
func (s *Service) EnsureIndexes(ctx context.Context) error {
	records := mongoRepo{s.db}.records()
	if _, err := records.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "queueJobID", Value: 1}}, Options: options.Index().SetUnique(true).SetSparse(true),
	}); err != nil {
		return err
	}
	_, err := s.db.Collection("cliprecommendationconfigs").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "channelID", Value: 1}}, Options: options.Index().SetUnique(true),
	})
	return err
}
