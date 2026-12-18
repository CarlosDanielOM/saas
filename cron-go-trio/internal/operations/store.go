package operations

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type service struct {
	env                *core.Env
	db                 *mongo.Database
	receipts, requests *mongo.Collection
	tw                 *twitch.Client
}

func open(ctx context.Context, env *core.Env) (*service, error) {
	db, err := env.Mongo.Database(ctx, "StreamOperations")
	if err != nil {
		return nil, err
	}
	journal := true
	opts := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal})
	s := &service{env: env, db: db, tw: twitch.New(env),
		receipts: db.Collection("stream_operations_receipts", opts),
		requests: db.Collection("stream_operations_reconciliations", opts)}
	return s, s.ensureIndexes(ctx)
}

// Mongoose builds these once on model initialization. Retry after a failed
// setup instead of permanently disabling the receipt retention policy.
var indexes struct {
	sync.Mutex
	ready *mongo.Database
}

func (s *service) ensureIndexes(ctx context.Context) error {
	indexes.Lock()
	defer indexes.Unlock()
	if indexes.ready == s.db {
		return nil
	}
	if _, err := s.receipts.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0),
	}); err != nil {
		return err
	}
	if _, err := s.requests.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "pending", Value: 1}, {Key: "nextAttemptAt", Value: 1}, {Key: "leaseUntil", Value: 1}},
	}); err != nil {
		return err
	}
	indexes.ready = s.db
	return nil
}

// EnqueueReconciliation coalesces authorization changes without disturbing
// any active lease. Its revision invalidates the previous owner's completion.
func EnqueueReconciliation(ctx context.Context, env *core.Env, id string) error {
	s, err := open(ctx, env)
	if err != nil {
		return err
	}
	_, err = s.requests.UpdateOne(ctx, bson.M{"_id": id}, bson.M{
		"$inc": bson.M{"revision": int32(1)},
		"$set": bson.M{"pending": true, "nextAttemptAt": env.Clock.Now()},
	}, options.UpdateOne().SetUpsert(true))
	return err
}

func (s *service) progress(ctx context.Context, key string) (map[string]outcome, error) {
	var row struct {
		Steps map[string]outcome `bson:"steps"`
	}
	err := s.receipts.FindOne(ctx, bson.M{"_id": key}).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return row.Steps, err
}

func (s *service) record(ctx context.Context, e domain.Event, name string, step outcome) error {
	_, err := s.receipts.UpdateOne(ctx, bson.M{"_id": e.EventKey}, bson.M{
		"$setOnInsert": bson.M{"channelID": e.ChannelID, "expiresAt": e.ExpiresAt},
		"$set":         bson.M{"steps." + name: step}}, options.UpdateOne().SetUpsert(true))
	return err
}

func newerFilter(e domain.Event) bson.M {
	return bson.M{"channelID": e.ChannelID, "source": bson.M{"$ne": "twitch-eventsub-test"},
		"type": bson.M{"$in": bson.A{"stream.started", "stream.ended"}},
		"$or":  bson.A{bson.M{"occurredAt": bson.M{"$gt": e.OccurredAt}}, bson.M{"occurredAt": e.OccurredAt, "_id": bson.M{"$gt": e.ID}}}}
}

func (s *service) newer(ctx context.Context, e domain.Event) (bool, error) {
	err := s.db.Collection("domain_events").FindOne(ctx, newerFilter(e), options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (s *service) auth(ctx context.Context, id string) (string, error) {
	var user bson.M
	err := s.db.Collection("users").FindOne(ctx, accountFilter(id), options.FindOne().SetProjection(bson.M{
		"accounts.type": 1, "accounts.id": 1, "accounts.actived": 1, "accounts.has_permissions": 1})).Decode(&user)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return "", err
	}
	for _, a := range doc.Array(user, "accounts") {
		if doc.String(a, "type") != "twitch" || doc.String(a, "id") != id {
			continue
		}
		if doc.Get(a, "actived") == false {
			return "account_deactivated", nil
		}
		if doc.Get(a, "has_permissions") == false {
			return "permissions_disabled", nil
		}
		return "", nil
	}
	return "", fmt.Errorf("Twitch account %s not found", id)
}

type request struct {
	ID            string    `bson:"_id"`
	Revision      int64     `bson:"revision"`
	NextAttemptAt time.Time `bson:"nextAttemptAt"`
}

func claim(now time.Time, token string) (bson.M, bson.M) {
	return bson.M{"pending": true, "nextAttemptAt": bson.M{"$lte": now},
			"$or": bson.A{bson.M{"leaseUntil": bson.M{"$exists": false}}, bson.M{"leaseUntil": bson.M{"$lte": now}}}},
		bson.M{"$set": bson.M{"leaseToken": token, "leaseUntil": now.Add(300 * time.Second)}}
}

func acknowledgement(row request, token string, now time.Time, failure error) (bson.M, bson.M) {
	match := bson.M{"_id": row.ID, "revision": doc.NumberValue(float64(row.Revision)), "leaseToken": token, "leaseUntil": bson.M{"$gt": now}}
	unset := bson.M{"leaseToken": 1, "leaseUntil": 1}
	set := bson.M{"pending": false}
	if failure != nil {
		set = bson.M{"lastError": doc.LimitRunes(failure.Error(), 8000), "nextAttemptAt": now.Add(time.Minute)}
	} else {
		unset["lastError"] = 1
	}
	return match, bson.M{"$set": set, "$unset": unset}
}

// RecoverReconciliations is called by stream-analytics under its sampling lock.
// A failed channel stays pending. Storage errors abort this pass only.
func RecoverReconciliations(ctx context.Context, env *core.Env) error {
	s, err := open(ctx, env)
	if err != nil {
		return err
	}
	r := runner{s, env.Clock}
	opts := options.FindOneAndUpdate().SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).SetReturnDocument(options.After)
	for range 10 {
		if err := ctx.Err(); err != nil {
			return err
		}
		token := doc.NewUUID()
		filter, update := claim(env.Clock.Now(), token)
		var row request
		err := s.requests.FindOneAndUpdate(ctx, filter, update, opts).Decode(&row)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil
		}
		if err != nil {
			return err
		}
		endItem := core.BeginWorkerItem(env, row.NextAttemptAt)
		failed := r.reconcile(ctx, row.ID, row.Revision)
		match, ack := acknowledgement(row, token, env.Clock.Now(), failed)
		acknowledged, err := s.requests.UpdateOne(ctx, match, ack)
		// Revision changes must not clear the new request. Release only this token.
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_, releaseErr := s.requests.UpdateOne(release, bson.M{"_id": row.ID, "leaseToken": token}, bson.M{"$unset": bson.M{"leaseToken": 1, "leaseUntil": 1}})
		cancel()
		if failed != nil && err == nil && acknowledged.MatchedCount > 0 {
			core.WorkerRetry(env)
		}
		endItem(errors.Join(failed, err, releaseErr))
		if err != nil || releaseErr != nil {
			return errors.Join(err, releaseErr)
		}
	}
	return nil
}
