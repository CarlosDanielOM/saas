package domain

import (
	"context"
	"errors"
	"maps"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// Keep the driver boundary small enough to exercise the actual queries and
// failure transitions with in-memory BSON cursors.
type collection interface {
	Indexes() mongo.IndexView
	Find(context.Context, any, ...options.Lister[options.FindOptions]) (*mongo.Cursor, error)
	FindOne(context.Context, any, ...options.Lister[options.FindOneOptions]) *mongo.SingleResult
	FindOneAndUpdate(context.Context, any, any, ...options.Lister[options.FindOneAndUpdateOptions]) *mongo.SingleResult
	UpdateOne(context.Context, any, any, ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error)
	UpdateMany(context.Context, any, any, ...options.Lister[options.UpdateManyOptions]) (*mongo.UpdateResult, error)
	BulkWrite(context.Context, []mongo.WriteModel, ...options.Lister[options.BulkWriteOptions]) (*mongo.BulkWriteResult, error)
}

const receiptCollection = "domain_event_deliveries"

type Store struct {
	queue                            *valkeyQueue
	mirror                           collection // archived receipts
	command                          func(context.Context, bson.Raw) error
	dispatch                         dispatchState
	journal, deliveries, checkpoints collection
	env                              *core.Env
	Batch, MaxAttempts               int
	Lease                            time.Duration
}

func Open(db *mongo.Database, env *core.Env, batch, attempts int, lease time.Duration) *Store {
	journal := true
	opts := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal})
	return &Store{
		journal: db.Collection("domain_events", opts), deliveries: db.Collection(receiptCollection, opts),
		checkpoints: db.Collection("domain_event_checkpoints", opts), env: env,
		Batch: min(max(batch, 1), 500), MaxAttempts: max(1, attempts), Lease: max(lease, 5*time.Second)}
}

type delivery struct {
	ID           bson.ObjectID `bson:"_id"`
	EventID      bson.ObjectID `bson:"eventID"`
	Status       string        `bson:"status"`
	Attempts     int           `bson:"attempts"`
	Token        *string       `bson:"leaseToken"`
	FirstAttempt *time.Time    `bson:"firstAttemptAt"`
	LockedUntil  time.Time     `bson:"lockedUntil"`
	NextAttempt  time.Time     `bson:"nextAttemptAt"`
}

func initial(consumer string, e Event, now time.Time) bson.M {
	return bson.M{"consumer": consumer, "topic": e.Topic, "eventID": e.ID, "eventKey": e.EventKey,
		"status": "pending", "attempts": 0, "nextAttemptAt": nil, "lockedUntil": nil, "leaseToken": nil,
		"lastError": "", "lastErrorCode": "", "lastPrerequisiteKind": "", "lastAttemptDurationMs": nil,
		"lastDeadLetterError": "", "firstAttemptAt": nil, "completedAt": nil, "skipReason": "",
		"deadLetteredAt": nil, "replayCount": 0, "lastReplayedAt": nil, "expiresAt": e.ExpiresAt,
		"createdAt": now, "updatedAt": now}
}
func (s *Store) ensure(ctx context.Context, id string, e Event) (delivery, error) {
	if s.queue != nil {
		return queuedDelivery(ctx, id, e)
	}
	var d delivery
	key := bson.M{"consumer": id, "eventKey": e.EventKey}
	err := s.deliveries.FindOneAndUpdate(ctx, key, bson.M{"$setOnInsert": initial(id, e, s.env.Clock.Now())},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&d)
	if mongo.IsDuplicateKeyError(err) {
		err = s.deliveries.FindOne(ctx, key).Decode(&d)
	}
	return d, err
}

func (d Definition) admission(ids bson.M) bson.M {
	filter := maps.Clone(d.Filter)
	if filter == nil {
		filter = bson.M{}
	}
	filter["topic"] = d.Topic
	filter["schemaVersion"] = 1
	filter["_id"] = ids
	return filter
}

type eventRef struct {
	ID bson.ObjectID `bson:"_id"`
}

// journalIDs reads IDs in order. It decodes nothing else: the dispatcher goes
// through every event this way.
func (s *Store) journalIDs(ctx context.Context, filter bson.M, hint string, limit int) ([]bson.ObjectID, error) {
	cur, err := s.journal.Find(ctx, filter, options.Find().SetHint(hint).SetSort(bson.D{{Key: "_id", Value: 1}}).
		SetLimit(int64(limit)).SetBatchSize(int32(limit)).SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var ids []bson.ObjectID
	for cur.Next(ctx) {
		id, ok := cur.Current.Lookup("_id").ObjectIDOK()
		if !ok {
			return nil, errMalformed
		}
		ids = append(ids, id)
	}
	return ids, cur.Err()
}

func (s *Store) ids(ctx context.Context, filter bson.M) ([]eventRef, error) {
	cur, err := s.journal.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(s.Batch)).SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	var refs []eventRef
	err = cur.All(ctx, &refs)
	return refs, err
}

// Dispatch deliberately does not consult checkpoints. A late insert with a lower
// ObjectID must still fan out, and any partial failure must leave intent intact.
func (s *Store) Dispatch(ctx context.Context, defs []Definition) (int, error) {
	if s.queue != nil {
		pass, err := s.DispatchPass(ctx, defs)
		return pass.Acknowledged, err
	}
	cur, err := s.journal.Find(ctx, bson.M{"dispatchPending": true}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(s.Batch)).
		SetProjection(bson.M{"eventKey": 1, "topic": 1, "schemaVersion": 1, "occurredAt": 1, "journaledAt": 1, "expiresAt": 1}))
	if err != nil {
		return 0, err
	}
	var events []Event
	if err = cur.All(ctx, &events); err != nil || len(events) == 0 {
		return 0, err
	}
	ids := make([]bson.ObjectID, len(events))
	byID := make(map[bson.ObjectID]*Event, len(events))
	for i := range events {
		ids[i] = events[i].ID
		byID[ids[i]] = &events[i]
	}
	batch := bson.M{"$in": ids}
	for _, def := range defs {
		matches, err := s.ids(ctx, def.admission(batch))
		if err != nil {
			return 0, err
		}
		for _, match := range matches {
			e := byID[match.ID]
			if e == nil || e.SchemaVersion != 1 {
				continue
			}
			d, err := s.ensure(ctx, def.ID, *e)
			if err != nil {
				return 0, err
			}
			now := s.env.Clock.Now()
			if status, reason := def.policy(*e, now); status != "" {
				if _, err = s.update(ctx, guard{id: d.ID, now: now}, policyResult(status, reason, now, nil), false); err != nil {
					return 0, err
				}
			}
		}
	}
	_, err = s.journal.UpdateMany(ctx, bson.M{"dispatchPending": true, "_id": batch}, bson.M{"$set": bson.M{"dispatchPending": false}})
	if err != nil {
		return 0, err
	}
	return len(events), nil
}

func readyFilter(def Definition, now time.Time) bson.M {
	return bson.M{"consumer": def.ID, "topic": def.Topic, "$or": bson.A{
		bson.M{"status": "pending"}, bson.M{"status": "retry", "nextAttemptAt": bson.M{"$lte": now}},
		bson.M{"status": "processing", "$or": shared.DueOrUnset("lockedUntil", now)},
	}}
}

func (s *Store) ready(ctx context.Context, def Definition) ([]delivery, error) {
	cur, err := s.deliveries.Find(ctx, readyFilter(def, s.env.Clock.Now()), options.Find().SetLimit(int64(s.Batch)).
		SetSort(bson.D{{Key: "updatedAt", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []delivery
	err = cur.All(ctx, &rows)
	return rows, err
}

// Once an event has been handled, its writes must survive the stopping
// signal. The supervising process still enforces the consumer grace deadline.
func finishWrite(stop context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(stop), core.CloseTimeout)
}

func checkpointUpdate(id bson.ObjectID, now time.Time) bson.M {
	return bson.M{"$max": bson.M{"lastEventID": id}, "$setOnInsert": bson.M{"createdAt": now}, "$set": bson.M{"updatedAt": now}}
}

func (s *Store) advance(stop context.Context, key bson.M, id bson.ObjectID) error {
	ctx, cancel := finishWrite(stop)
	defer cancel()
	update := checkpointUpdate(id, s.env.Clock.Now())
	_, err := s.checkpoints.UpdateOne(ctx, key, update, options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		_, err = s.checkpoints.UpdateOne(ctx, key, update)
	}
	return err
}

type DrainResult struct{ Ready, Scanned, Succeeded, Skipped, AlreadyComplete, Retried, Dead, Deferred int }

func (r *DrainResult) add(result string) {
	switch result {
	case "succeeded":
		r.Succeeded++
	case "skipped":
		r.Skipped++
	case "already-complete":
		r.AlreadyComplete++
	case "retry":
		r.Retried++
	case "dead":
		r.Dead++
	default:
		r.Deferred++
	}
}

// Drain finishes an active attempt on shutdown. Fetch history by ID so an entire
// batch of large provider documents isn't held across a slow handler.
func (s *Store) Drain(stop context.Context, def Definition, rt Runtime) (DrainResult, error) {
	if s.queue != nil {
		return s.drainQueued(stop, def, rt)
	}
	var r DrainResult
	rows, err := s.ready(stop, def)
	if err != nil {
		return r, err
	}
	r.Ready = len(rows)
	for _, d := range rows {
		if stop.Err() != nil {
			return r, nil
		}
		var e Event
		err = s.journal.FindOne(stop, bson.M{"_id": d.EventID}).Decode(&e)
		if errors.Is(err, mongo.ErrNoDocuments) {
			now := s.env.Clock.Now()
			write, cancel := finishWrite(stop)
			ok, err := s.update(write, guard{id: d.ID, now: now, exact: &d}, deadResult("journal_missing", "Journal event expired or was removed before delivery", now), false)
			cancel()
			if err != nil {
				return r, err
			}
			if ok {
				r.Dead++
			} else {
				r.Deferred++
			}
			continue
		}
		if err != nil {
			return r, err
		}
		result, err := s.process(stop, def, rt, e)
		if err != nil {
			return r, err
		}
		r.add(result)
	}
	if stop.Err() != nil {
		return r, nil
	}
	key := bson.M{"consumer": def.ID, "topic": def.Topic}
	var cp struct {
		Last bson.ObjectID `bson:"lastEventID"`
	}
	err = s.checkpoints.FindOne(stop, key).Decode(&cp)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return r, err
	}
	history, err := s.ids(stop, def.admission(bson.M{"$gt": cp.Last}))
	if err != nil {
		return r, err
	}
	for _, ref := range history {
		if stop.Err() != nil {
			break
		}
		var e Event
		err = s.journal.FindOne(stop, bson.M{"_id": ref.ID}).Decode(&e)
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			return r, err
		}
		r.Scanned++
		if err == nil && e.SchemaVersion == 1 {
			result, err := s.process(stop, def, rt, e)
			if err != nil {
				return r, err
			}
			r.add(result)
			if result == "deferred" {
				break
			}
		}
		if err = s.advance(stop, key, ref.ID); err != nil {
			return r, err
		}
	}
	return r, nil
}
