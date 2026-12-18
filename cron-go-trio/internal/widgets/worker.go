package widgets

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type worker struct {
	store  store
	clock  func() float64
	pick   choose
	poll   readPoll
	render Renderer
}

// Pass reads one indexed batch and advances each row in deadline order.
func Pass(ctx, stopping context.Context, env *core.Env, client *twitch.Client, render Renderer) (core.Outcome, error) {
	db, err := env.Mongo.Database(ctx, "widget-completion")
	if err != nil {
		return core.Outcome{}, err
	}
	s := newStore(db, false)
	w := worker{s, func() float64 { return float64(env.Clock.Now().UnixMilli()) }, random, twitchPoll(client), render}
	filter := bson.M{"dueAt": bson.M{"$ne": nil, "$lte": w.clock()}}
	opts := options.Find().SetSort(bson.D{{Key: "dueAt", Value: 1}}).SetLimit(10).SetProjection(bson.M{"_id": 1, "dueAt": 1})
	cursor, err := s.channels.Find(ctx, filter, opts)
	if err != nil {
		return core.Outcome{}, err
	}
	var rows []struct {
		ID  string  `bson:"_id"`
		Due float64 `bson:"dueAt"`
	}
	if err = cursor.All(ctx, &rows); err != nil {
		return core.Outcome{}, err
	}
	out := core.Outcome{}
	for _, row := range rows {
		if stopping.Err() != nil {
			break
		}
		finish := core.BeginWorkerItem(env, time.UnixMilli(int64(row.Due)))
		err = w.advance(ctx, row.ID)
		finish(err)
		if err != nil {
			return out, err
		}
		out.Events++
	}
	return out, nil
}

func (w *worker) advance(ctx context.Context, id string) error {
	for range 10 {
		row, err := load(ctx, w.store, id)
		if err != nil {
			return err
		}
		state, now := doc.Map(row, "state"), w.clock()
		if state["nextAt"] == nil || doc.Float(state, "nextAt") > now {
			return nil
		}
		filter := bson.M{"_id": id, "revision": row["revision"]}
		paid, err := w.store.premium(ctx, id)
		if err != nil {
			return err
		}
		if !paid {
			_, err = w.store.update(ctx, filter, bson.M{"$set": bson.M{"dueAt": now + 60000}})
			return err
		}
		switch state["phase"] {
		case "poll-starting":
			return w.launch(ctx, id, state, false)
		case "polling":
			if state["run"] == nil {
				return errors.New("missing widget poll run")
			}
			p := w.poll(ctx, id, doc.String(state, "run.pollId"))
			if err = pollResult(state, p, now, w.pick); err != nil {
				return err
			}
		default:
			changed, err := settle(state, now, w.pick)
			if err != nil || !changed {
				return err
			}
		}
		saved, err := w.store.update(ctx, filter, revisionUpdate(bson.M{"state": state, "dueAt": state["nextAt"]}))
		if err != nil {
			return err
		}
		if saved {
			if state["phase"] == "poll-starting" {
				return w.launch(ctx, id, state, true)
			}
			return nil
		}
	}
	return nil
}
