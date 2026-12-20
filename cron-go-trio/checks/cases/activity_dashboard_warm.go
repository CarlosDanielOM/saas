package main

import (
	"context"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/activity"
	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type dashboardStores struct{ *lab.Suite }

func (s dashboardStores) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	return s.DB, ctx.Err()
}
func (s dashboardStores) Client(ctx context.Context, _ string) (*redis.Client, error) {
	return s.Redis, ctx.Err()
}

// Exercise several passes in one process against the disposable stores.
// Separate --once processes cannot validate cache reuse or invalidation.
func activityCheckWarmDashboard(ctx context.Context, s *lab.Suite) error {
	if err := s.Reset(ctx); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	start := activityDayStart(time.Now()).Add(36 * time.Hour)
	clock := activityNewClock(start)
	stores := dashboardStores{s}
	env := &core.Env{Mongo: stores, Redis: stores, Clock: clock}
	fallback := func(context.Context, string) activity.EmoteCatalog {
		return activity.EmoteCatalog{Status: "unavailable"}
	}
	d, err := activity.NewDashboard(ctx, env, fallback, true)
	if err != nil {
		return err
	}
	const id = "998712"
	if err := activitySeedEmoteCache(ctx, s, id, []map[string]string{}, &start, start.Add(time.Hour).UnixMilli()); err != nil {
		return err
	}
	events := s.DB.Collection(activity.CollActivity)
	sums := s.DB.Collection(activity.CollSummary)
	states := s.DB.Collection(activity.CollState)
	state := bson.M{"_id": activity.DashboardStateID}
	insert := func(key string, at time.Time) error {
		_, err := events.InsertOne(ctx, activityStreamDoc(key, id, bson.NewObjectID(), at, 0, "command", start.Add(30*24*time.Hour), bson.M{"key": "$test", "label": "$$literal"}))
		return err
	}
	check := func(want int64, pending bool) error {
		row, err := activityFindRaw(ctx, sums, bson.M{"_id": id})
		if err != nil {
			return err
		}
		for _, period := range []string{"7", "30"} {
			count, err := activityMustInt64(row, "warm count", "payload", period, "commandRuns")
			if err != nil || count != want {
				return fmt.Errorf("warm count %v, want %d", count, want)
			}
			if label, _ := row.Lookup("payload", period, "commands", "0", "label").StringValueOK(); label != "$$literal" {
				return fmt.Errorf("wrong literal label")
			}
			if flag, err := activityMustBool(row, "warm pending", "payload", period, "pending"); err != nil || flag != pending {
				return fmt.Errorf("warm pending mismatch")
			}
			if at, err := activityMustDateTime(row, "warm cutoff", "payload", period, "to"); err != nil || !at.Equal(clock.Now()) {
				return fmt.Errorf("period cutoff mismatch")
			}
		}
		return nil
	}
	pass := func(n int, ready bool) error {
		out, err := d.Pass(ctx)
		if err != nil {
			return err
		}
		if out.Events != n || out.Ready != ready {
			return fmt.Errorf("outcome %d %v, want %d %v", out.Events, out.Ready, n, ready)
		}
		return nil
	}
	if err := insert("one", start); err != nil {
		return err
	}
	if err := pass(2, false); err != nil {
		return err
	}
	if err := check(1, false); err != nil {
		return err
	}
	clock.Advance(time.Minute)
	if err := pass(1, false); err != nil {
		return err
	}
	if err := check(1, false); err != nil {
		return err
	}
	clock.Advance(time.Second)
	if err := insert("two", clock.Now()); err != nil {
		return err
	}
	if err := pass(2, false); err != nil {
		return err
	}
	if err := check(2, false); err != nil {
		return err
	}
	// The processed flag reached Mongo before the checkpoint was cleared.
	// Rebuild once and report the later arrival immediately.
	if _, err := states.UpdateOne(ctx, state, bson.M{"$set": bson.M{"active": bson.M{"seq": 2, "ids": []string{"two"}}}}); err != nil {
		return err
	}
	clock.Advance(time.Second)
	if err := insert("three", start.Add(-time.Hour)); err != nil {
		return err
	}
	if err := pass(2, true); err != nil {
		return err
	}
	if err := check(2, true); err != nil {
		return err
	}
	clock.Advance(time.Second)
	if err := pass(2, false); err != nil {
		return err
	}
	if err := check(3, false); err != nil {
		return err
	}
	// A foreign lease must survive a guarded write miss and the durable
	// invalidation must still be visible after the lease expires.
	clock.Advance(time.Second)
	if _, err := sums.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"owner": "competitor", "leaseUntil": clock.Now().Add(time.Second)}}); err != nil {
		return err
	}
	if err := insert("four", clock.Now()); err != nil {
		return err
	}
	if err := pass(1, true); err != nil {
		return err
	}
	if err := sums.FindOne(ctx, bson.M{"_id": id, "owner": "competitor", "dirtyAt": clock.Now(), "nextRefreshAt": clock.Now()}).Err(); err != nil {
		return err
	}
	clock.Advance(time.Second)
	if err := pass(1, false); err != nil {
		return err
	}
	if err := check(4, false); err != nil {
		return err
	}
	clock.Advance(24 * time.Hour)
	if err := pass(1, false); err != nil {
		return err
	}
	if err := check(4, false); err != nil {
		return err
	}
	// Held projection leases must not block summary work. Exercise both
	// sides of the 100-channel limit with a real, independent summary lease.
	at := clock.Now()
	if _, err := states.UpdateOne(ctx, state, bson.M{"$set": bson.M{"leaseUntil": at.Add(time.Minute)}}); err != nil {
		return err
	}
	var due []any
	for i := range 101 {
		due = append(due, bson.M{"_id": fmt.Sprintf("held-%d", i), "dirtyAt": at, "nextRefreshAt": at, "leaseUntil": time.UnixMilli(0)})
	}
	if _, err := sums.InsertMany(ctx, due); err != nil {
		return err
	}
	if err := pass(1, true); err != nil {
		return err
	}
	if err := pass(1, true); err != nil {
		return err
	}
	if n, err := sums.CountDocuments(ctx, bson.M{"nextRefreshAt": at}); err != nil || n != 99 {
		return fmt.Errorf("held lease failed to drain summaries")
	}
	if _, err := states.UpdateOne(ctx, state, bson.M{"$set": bson.M{"leaseUntil": time.UnixMilli(0)}}); err != nil {
		return err
	}
	if err := pass(99, false); err != nil {
		return err
	}

	// Simulate a malformed count in one channel. Healthy neighbors must
	// make progress, and only the failing channel should be backed off.
	for _, ch := range []string{"bad", "good"} {
		if _, err := sums.InsertOne(ctx, bson.M{"_id": ch, "dirtyAt": at, "nextRefreshAt": at, "leaseUntil": time.UnixMilli(0)}); err != nil {
			return err
		}
	}
	if _, err := s.DB.Collection(activity.CollDaily).InsertOne(ctx, bson.M{"_id": "bad-count", "channelID": "bad", "day": activityDayStart(at), "expiresAt": at.Add(time.Hour), "kind": "command", "key": "x", "count": "bogus"}); err != nil {
		return err
	}
	if err := pass(0, true); err != nil {
		return err
	}
	failed := 0
	for range 2 {
		if _, err := d.Pass(ctx); err != nil {
			failed++
		}
	}
	if failed != 1 {
		return fmt.Errorf("malformed count was not isolated")
	}
	if err := sums.FindOne(ctx, bson.M{"_id": "good", "updatedAt": at, "error": false}).Err(); err != nil {
		return err
	}
	return sums.FindOne(ctx, bson.M{"_id": "bad", "error": true, "nextRefreshAt": at.Add(30 * time.Second)}).Err()
}
