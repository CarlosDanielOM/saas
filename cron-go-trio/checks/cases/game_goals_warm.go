package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"dimacron/internal/goals"
	goalsjob "dimacron/internal/jobs/goals"
	"dimacron/internal/widgetfeed"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type warmGoalStores struct {
	db    *mongo.Database
	cache *redis.Client
}

func (s warmGoalStores) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	return s.db, ctx.Err()
}
func (s warmGoalStores) Client(ctx context.Context, _ string) (*redis.Client, error) {
	return s.cache, ctx.Err()
}

type warmGoalClock struct {
	core.Clock
	at time.Time
}

func (c *warmGoalClock) Now() time.Time { return c.at }

type warmGoalLog struct{ failures int }

func (*warmGoalLog) Info(string, core.Fields)    {}
func (*warmGoalLog) Warn(string, core.Fields)    {}
func (l *warmGoalLog) Error(string, core.Fields) { l.failures++ }

const (
	warmA, warmB, warmD, warmR, warmX = "991721", "991722", "991723", "991724", "991725"
)

func warmRow(channel, goal string, at float64, amount int) bson.M {
	return bson.M{"_id": bson.NewObjectID().Hex(), "channel": channel, "goal": goal, "occurredAt": at, "amount": amount}
}

// gameGoalsWarm runs several passes in one process against real Mongo and
// counts their commands: separate --once processes never reach the proof.
func gameGoalsWarm(ctx context.Context, s *lab.Suite) error {
	if s.DB.Name() != "cron_trio_lab_goals" || os.Getenv("MONGO_URI") != "mongodb://mongo:27017/cron_trio_lab" {
		return errors.New("refusing to count commands outside the goals lab")
	}
	if err := s.Reset(ctx); err != nil {
		return err
	}
	var mu sync.Mutex
	var seen []string
	monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		if e.DatabaseName == s.DB.Name() {
			coll, _ := e.Command.Lookup(e.CommandName).StringValueOK()
			mu.Lock()
			seen = append(seen, e.CommandName+" "+coll)
			mu.Unlock()
		}
	}}
	client, err := mongo.Connect(options.Client().ApplyURI(os.Getenv("MONGO_URI")).SetDirect(true).SetMonitor(monitor))
	if err != nil {
		return err
	}
	defer func() { _ = client.Disconnect(context.WithoutCancel(ctx)) }()

	g := &gameLab{ctx: ctx, Suite: s}
	start := float64(time.Now().UnixMilli())
	clock := &warmGoalClock{at: time.UnixMilli(int64(start))}
	logs := &warmGoalLog{}
	env := &core.Env{Mongo: warmGoalStores{client.Database(s.DB.Name()), nil}, Clock: clock, Log: logs}
	var sent []string
	deliver := func(_ context.Context, channel, _, _ string, a goals.Action) error {
		sent = append(sent, channel+" "+a.Text)
		return nil
	}
	say := func(text string) bson.M { return bson.M{"type": "message", "text": text} }
	total := func(id string, target int) bson.M {
		return bson.M{"id": id, "mode": "total", "metric": "bits", "target": target, "actions": bson.M{"completion": say("warm " + id)}}
	}
	fixed := func(id string, ends float64, actions bson.M) bson.M {
		return bson.M{"id": id, "mode": "fixed", "metric": "bits", "target": 5, "startsAt": start - 1000, "endsAt": ends, "actions": actions}
	}
	for _, id := range []string{warmA, warmB, warmD, warmR} {
		g.account(id, "premium")
	}
	g.insert(gameGoalsStore,
		bson.M{"_id": warmA, "revision": 1, "goals": bson.A{total("g", 10), total("h", 100)}},
		bson.M{"_id": warmB, "revision": 1, "goals": bson.A{fixed("f", start+3600000, bson.M{"completion": say("warm f")})}},
		bson.M{"_id": warmD, "revision": 1, "goals": bson.A{fixed("late", start+60000, bson.M{"failure": say("warm late")})}},
		bson.M{"_id": warmX, "revision": 4, "goals": bson.A{}})
	g.insert(gameTotals, warmRow(warmA, "g", start-1000, 4), warmRow(warmB, "f", start-1000, 1), warmRow(warmD, "late", start-1000, 1), warmRow(warmX, "old", start-1000, 1))
	if g.err != nil {
		return g.err
	}
	p, err := goals.New(ctx, env, deliver)
	if err != nil {
		return err
	}
	run := func(p *goals.Pass, at float64, want int, label string) {
		if g.err != nil {
			return
		}
		clock.at = time.UnixMilli(int64(at))
		mu.Lock()
		seen = nil
		mu.Unlock()
		_, err := p.Run(ctx)
		mu.Lock()
		got := slices.Clone(seen)
		mu.Unlock()
		g.check(err)
		g.require(len(got) == want, fmt.Sprintf("%s: %d Mongo commands %q, want %d", label, len(got), got, want))
	}
	run(p, start, 2, "cold pass")
	run(p, start+5000, 1, "quiet poll")
	g.insert(gameTotals, warmRow(warmA, "g", start+5000, 6))
	run(p, start+10000, 6, "counted insert")
	g.expect(gameGoalsStore, warmA, bson.M{"revision": 1, "outcomes.g.phase": "completed", "outcomes.g.actionStatus": "finished"})
	run(p, start+15000, 1, "settled poll")

	// Deleting a goal bumps the revision first and removes its rows later.
	_, err = s.DB.Collection(gameGoalsStore).UpdateOne(ctx, bson.M{"_id": warmA},
		bson.M{"$set": bson.M{"goals": bson.A{total("h", 100)}}, "$unset": bson.M{"outcomes.g": 1}, "$inc": bson.M{"revision": 1}})
	g.check(err)
	run(p, start+20000, 3, "configuration change")
	run(p, start+25000, 1, "poll with an orphaned goal")
	_, err = s.DB.Collection(gameTotals).DeleteMany(ctx, bson.M{"channel": warmA, "goal": "g"})
	g.check(err)
	g.insert(gameTotals, warmRow(warmB, "f", start+25000, 2), warmRow(warmB, "f", start+25000, 2))
	run(p, start+30000, 6, "silent insert beside a delayed cleanup")
	g.expect(gameGoalsStore, warmB, bson.M{"outcomes.f.phase": "completed", "outcomes.f.actionStatus": "finished"})
	run(p, start+35000, 1, "poll after the cleanup")
	run(p, start+56000, 1, "poll before a deadline")
	g.require(p.Next() == 4*time.Second, "deadline wait")
	run(p, start+60000, 5, "deadline")
	g.expect(gameGoalsStore, warmD, bson.M{"outcomes.late.phase": "failed", "outcomes.late.actionStatus": "finished"})
	run(p, start+65000, 1, "poll after the deadline")

	// A restart finds the late row of the deleted goal; an expiring row stays hot.
	g.insert(gameTotals, warmRow(warmA, "g", start+65000, 50))
	g.insert(gameGoalsStore, bson.M{"_id": warmR, "revision": 1, "goals": bson.A{bson.M{"id": "w", "mode": "rolling", "metric": "bits", "target": 3, "windowSeconds": 3600, "startsAt": start - 1000}}})
	ttl := warmRow(warmR, "w", start+65000, 1)
	ttl["expiresAt"] = time.UnixMilli(int64(start) + 3600000)
	g.insert(gameTotals, ttl)
	restarted, err := goals.New(ctx, env, deliver)
	if err != nil {
		return err
	}
	run(restarted, start+70000, 2, "restart")
	run(restarted, start+75000, 3, "poll with a hot channel")
	_, err = s.DB.Collection(gameTotals).DeleteOne(ctx, bson.M{"_id": ttl["_id"]}) // as the TTL monitor would
	g.check(err)
	g.insert(gameTotals, warmRow(warmA, "h", start+75000, 100))
	run(restarted, start+80000, 6, "silent insert beside an expiry")
	g.expect(gameGoalsStore, warmA, bson.M{"revision": 2, "outcomes.h.phase": "completed", "outcomes.g": gameAbsent{}})
	run(restarted, start+85000, 3, "poll after the expiry")
	g.require(slices.Equal(sent, []string{warmA + " warm g", warmB + " warm f", warmD + " warm late", warmA + " warm h"}), fmt.Sprintf("deliveries %q", sent))
	g.require(logs.failures == 0, "goal evaluation errors")
	if g.err != nil {
		return g.err
	}
	return gameGoalsWake(ctx, s)
}

// gameGoalsWake times one widget-feed hint through the real worker loop.
func gameGoalsWake(parent context.Context, s *lab.Suite) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if err := s.Reset(ctx); err != nil {
		return err
	}
	g := &gameLab{ctx: ctx, Suite: s}
	start := float64(time.Now().UnixMilli())
	goal := func(id string) bson.M {
		return bson.M{"id": id, "mode": "total", "metric": "bits", "target": 1, "startsAt": start - 1000}
	}
	g.account(warmA, "premium")
	g.insert(gameGoalsStore, bson.M{"_id": warmA, "revision": 1, "goals": bson.A{goal("ready"), goal("hint")}})
	g.insert(gameTotals, warmRow(warmA, "ready", start-1000, 1))
	if g.err != nil {
		return g.err
	}
	stores := warmGoalStores{s.DB, s.Redis}
	env := core.NewEnv([]string{"--worker=goals"})
	defer env.Close(parent)
	env.Mongo, env.Redis = stores, stores
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "redis", "DRAGONFLY_PORT": "6379", "OBSERVABILITY_DISABLED": "true", "CRON_WORKER_NAME": "goals"}
	work, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- goalsjob.Run(work, env) }()
	settled := func(id string) bool {
		n, err := s.DB.Collection(gameGoalsStore).CountDocuments(ctx, bson.M{"_id": warmA, "outcomes." + id + ".phase": "completed"})
		g.check(err)
		return n == 1
	}
	wait := func(id string) {
		for g.err == nil && ctx.Err() == nil && !settled(id) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	wait("ready") // the first pass ran and the listener had time to subscribe
	time.Sleep(300 * time.Millisecond)
	g.insert(gameTotals, warmRow(warmA, "hint", float64(time.Now().UnixMilli()), 1))
	at := time.Now()
	g.check(widgetfeed.Refresh(ctx, widgetfeed.Redis(stores, "goals"), warmA, at.UnixMilli()))
	wait("hint")
	elapsed := time.Since(at)
	stop()
	g.check(<-done)
	g.check(ctx.Err())
	g.require(elapsed < goals.Poll/2, fmt.Sprintf("hint settled after %s", elapsed.Round(time.Millisecond)))
	return g.err
}
