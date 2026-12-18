package roulette

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type channelDoc struct {
	Revision int            `bson:"revision"`
	State    State          `bson:"state"`
	DueAt    *float64       `bson:"dueAt"`
	Receipts []bson.M       `bson:"receipts"`
	Actions  []WinnerAction `bson:"actions"`
}

type store interface {
	read(context.Context, string, bool) (*channelDoc, error)
	save(context.Context, string, int, bson.M) (bool, error)
	finish(context.Context, string, string, string, float64) error
	due(context.Context, string, float64, int64) ([]string, error)
}

type mongoStore struct{ coll *mongo.Collection }

func (m mongoStore) read(ctx context.Context, id string, create bool) (*channelDoc, error) {
	var row channelDoc
	filter := bson.M{"_id": id}
	err := m.coll.FindOne(ctx, filter).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		if !create {
			return nil, nil
		}
		_, err = m.coll.InsertOne(ctx, bson.M{"_id": id, "revision": 0, "state": State{Roulettes: []*Wheel{}, History: []Draw{}}, "tokenHash": nil, "dueAt": nil, "receipts": bson.A{}, "actions": bson.A{}, "actionDueAt": nil})
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			return nil, err
		}
		err = m.coll.FindOne(ctx, filter).Decode(&row)
	}
	return &row, err
}

func (m mongoStore) save(ctx context.Context, id string, revision int, set bson.M) (bool, error) {
	result, err := m.coll.UpdateOne(ctx, bson.M{"_id": id, "revision": revision}, bson.M{"$set": set, "$inc": bson.M{"revision": 1}})
	return err == nil && result.ModifiedCount != 0, err
}

func (m mongoStore) finish(ctx context.Context, id, draw, status string, now float64) error {
	_, err := m.coll.UpdateOne(ctx, bson.M{"_id": id, "actions": bson.M{"$elemMatch": bson.M{"drawId": draw, "status": "running"}}},
		bson.M{"$set": bson.M{"actions.$.status": status, "actions.$.finishedAt": now}, "$inc": bson.M{"revision": 1}})
	return err
}

func (m mongoStore) due(ctx context.Context, field string, now float64, limit int64) ([]string, error) {
	opts := options.Find().SetProjection(bson.M{"_id": 1}).SetLimit(limit)
	if field == "actionDueAt" {
		opts.SetSort(bson.D{{Key: field, Value: 1}})
	}
	cur, err := m.coll.Find(ctx, bson.M{field: bson.M{"$ne": nil, "$lte": now}}, opts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var ids []string
	for cur.Next(ctx) {
		var row struct {
			ID string `bson:"_id"`
		}
		if err := cur.Decode(&row); err != nil {
			return nil, err
		}
		ids = append(ids, row.ID)
	}
	return ids, cur.Err()
}

type Service struct {
	env   *core.Env
	store store
	now   func() float64
	roll  func(int) int
	log   core.Logger
}

func New(db *mongo.Database, env *core.Env) *Service {
	return &Service{env: env, store: mongoStore{db.Collection("roulette_channels")}, now: func() float64 { return float64(env.Clock.Now().UnixMilli()) }, roll: ticket, log: env.Log}
}

func (s *Service) settled(ctx context.Context, id string) (*channelDoc, bool, float64, error) {
	if _, err := Text(id, "channel", 100); err != nil {
		return nil, false, 0, err
	}
	for range 20 {
		row, err := s.store.read(ctx, id, true)
		if err != nil {
			return nil, false, 0, err
		}
		now := s.now()
		if !row.State.settle(now) {
			return row, false, now, nil
		}
		saved, err := s.store.save(ctx, id, row.Revision, bson.M{"state": row.State, "dueAt": row.State.due()})
		if err != nil {
			return nil, false, 0, err
		}
		if saved {
			return row, true, now, nil
		}
	}
	return nil, false, 0, Error("Roulette is busy")
}

func (s *Service) Snapshot(ctx context.Context, id string) (*State, error) {
	row, _, _, err := s.settled(ctx, id)
	if err != nil {
		return nil, err
	}
	return &row.State, nil
}

func (s *Service) SettleDue(ctx, stop context.Context) (core.Outcome, error) {
	ids, err := s.store.due(ctx, "dueAt", s.now(), 100)
	if err != nil {
		return core.Outcome{}, err
	}
	var outcome core.Outcome
	blocked := false
	for _, id := range ids {
		if stop.Err() != nil {
			return outcome, nil
		}
		finish := core.BeginWorkerItem(s.env, time.Time{})
		row, changed, now, err := s.settled(ctx, id)
		finish(err)
		if err != nil {
			return outcome, err
		}
		if changed {
			outcome.Events++
		} else if row.DueAt != nil && *row.DueAt <= now {
			blocked = true
		}
	}
	// Avoid hot polling on a stale indexed deadline with nothing to settle.
	if len(ids) > 0 && !blocked {
		rows, err := s.store.due(ctx, "dueAt", s.now(), 1)
		outcome.Ready = len(rows) > 0
		return outcome, err
	}
	return outcome, nil
}

const AliasConflict = Error("Alias already exists in this channel")

// Execute is the single-action AST path. Web-only idempotency receipts
// are retained across these writes, but AST calls never mint a receipt.
func (s *Service) Execute(ctx context.Context, id string, a Action) (string, error) {
	if a.Actor != nil && (doc.RuneCount(a.Actor.UserID) > 100 || doc.RuneCount(a.Actor.UserLogin) > 100 || doc.RuneCount(a.Actor.UserDisplayName) > 120 || doc.RuneCount(a.Actor.ArgumentText()) > 2000) {
		return "", Error("Invalid draw actor")
	}
	if _, err := Text(id, "channel", 100); err != nil {
		return "", err
	}
	for range 20 {
		row, err := s.store.read(ctx, id, true)
		if err != nil {
			return "", err
		}
		now := s.now()
		row.State.settle(now)
		result, err := row.State.apply(a, now, s.roll)
		if err != nil {
			return "", err
		}
		actions, err := row.actionsFor(a)
		if err != nil {
			return "", err
		}
		aliases := make(map[string]bool)
		for _, r := range row.State.Roulettes {
			if aliases[r.Alias] {
				return "", AliasConflict
			}
			aliases[r.Alias] = true
		}
		for _, r := range row.State.Roulettes {
			if aliases[r.ID] {
				return "", AliasConflict
			}
		}
		data, err := doc.Marshal(row.State)
		if err != nil {
			return "", err
		}
		if len(data) > 4*1024*1024 {
			return "", Error("Channel roulette storage limit reached")
		}
		receipts := []bson.M{}
		for _, r := range row.Receipts {
			if now-doc.Float(r, "at") < 86400000 {
				receipts = append(receipts, r)
			}
		}
		saved, err := s.store.save(ctx, id, row.Revision, bson.M{
			"actions": actions, "actionDueAt": actionDue(actions),
			"state": row.State, "dueAt": row.State.due(),
			"receipts": receipts[max(0, len(receipts)-200):],
		})
		if err != nil {
			return "", err
		}
		if saved {
			return result, nil
		}
	}
	return "", Error("Roulette is busy; retry with the same idempotency key")
}
