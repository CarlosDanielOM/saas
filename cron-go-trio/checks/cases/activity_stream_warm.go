package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/jobs/streamactivity"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const streamWarmChannel = "99020201"

type streamWarmStores struct {
	db    *mongo.Database
	cache *redis.Client
}

func (s streamWarmStores) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	return s.db, ctx.Err()
}
func (s streamWarmStores) Client(ctx context.Context, _ string) (*redis.Client, error) {
	return s.cache, ctx.Err()
}

type streamQuietLog struct{}

func (streamQuietLog) Info(string, core.Fields)  {}
func (streamQuietLog) Warn(string, core.Fields)  {}
func (streamQuietLog) Error(string, core.Fields) {}

// streamSlowClock keeps real time but stretches every wait tenfold: only a
// wake hint explains a reaction well inside the shortest idle poll.
type streamSlowClock struct{ core.RealClock }

func (streamSlowClock) After(d time.Duration) <-chan time.Time { return time.After(10 * d) }
func (c streamSlowClock) Sleep(ctx context.Context, d time.Duration) error {
	return c.RealClock.Sleep(ctx, 10*d)
}

type streamWarm struct {
	ctx                            context.Context
	s                              *lab.Suite
	env                            *core.Env
	activities, aggregates, states *mongo.Collection
	mu                             sync.Mutex
	seen                           []string
	sess                           bson.ObjectID
	base, exp                      time.Time
	n                              int
}

// activityCheckStreamWarm runs the projector in one process against the
// disposable stores: separate --once processes never reach the warm path.
// It covers command counts, restarts, interrupted writes, replay order, the
// burst cap and a real capture wake.
func activityCheckStreamWarm(ctx context.Context, s *lab.Suite) error {
	if s.DB.Name() != "cron_trio_lab_stream_activity" || os.Getenv("MONGO_URI") != "mongodb://mongo:27017/cron_trio_lab" {
		return errors.New("refusing to count commands outside the stream-activity lab")
	}
	if err := s.Reset(ctx); err != nil {
		return err
	}
	w := &streamWarm{ctx: ctx, s: s, activities: s.DB.Collection(activity.CollActivity), aggregates: s.DB.Collection(activity.CollAggregates),
		states: s.DB.Collection(activity.CollState), sess: bson.NewObjectID()}
	monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		if e.DatabaseName != s.DB.Name() && e.CommandName != "bulkWrite" {
			return
		}
		coll, _ := e.Command.Lookup(e.CommandName).StringValueOK()
		w.mu.Lock()
		w.seen = append(w.seen, strings.TrimSpace(e.CommandName+" "+coll))
		w.mu.Unlock()
	}}
	client, err := mongo.Connect(options.Client().ApplyURI(os.Getenv("MONGO_URI")).SetDirect(true).SetMonitor(monitor))
	if err != nil {
		return err
	}
	defer func() { _ = client.Disconnect(context.WithoutCancel(ctx)) }()
	stores := streamWarmStores{client.Database(s.DB.Name()), s.Redis}
	w.env = &core.Env{Mongo: stores, Redis: stores, Clock: core.RealClock{}, Log: streamQuietLog{}, Vars: core.MapVars{}}
	now := time.Now().UTC().Truncate(time.Millisecond)
	w.base, w.exp = now.Add(-30*time.Minute), now.Add(24*time.Hour)
	for _, step := range []func() error{w.checkCounts, w.checkRestart, w.checkFailedAck, w.checkAckBeforeClear, w.checkReplayOrder,
		w.checkNearExpiry, w.checkBurst, w.checkPartialAck, w.checkReturningActor, w.checkStaleClaim, w.checkWake} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func (w *streamWarm) commands() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := slices.Clone(w.seen)
	w.seen = nil
	return out
}

func (w *streamWarm) pass(p *activity.StreamProjector) (core.Outcome, []string, error) {
	w.commands()
	out, err := p.Pass(w.ctx)
	return out, w.commands(), err
}

// chat inserts one message per actor in batch order at the given offset.
func (w *streamWarm) chat(offset float64, exp time.Time, actors ...string) ([]string, error) {
	docs := make([]any, len(actors))
	ids := make([]string, len(actors))
	for i, actor := range actors {
		w.n++
		ids[i] = fmt.Sprintf("warm-%05d", w.n)
		docs[i] = activityStreamDoc(ids[i], streamWarmChannel, w.sess, w.base.Add(time.Duration(w.n)*time.Millisecond), offset, "message", exp,
			bson.M{"actor": actor, "actorLabel": actor})
	}
	_, err := w.activities.InsertMany(w.ctx, docs)
	return ids, err
}

func (w *streamWarm) expectChart(label string, bucket float64, messages, chatters int64) error {
	row, err := activityFindRaw(w.ctx, w.aggregates, bson.M{"_id": activitySHA256JSON(streamWarmChannel, w.sess.Hex(), "chart", "", "", "", bucket)})
	if err != nil {
		return fmt.Errorf("%s: chart %v: %w", label, bucket, err)
	}
	m, err1 := activityMustInt64(row, label, "messages")
	c, err2 := activityMustInt64(row, label, "chatters")
	if err := errors.Join(err1, err2); err != nil || m != messages || c != chatters {
		return fmt.Errorf("%s: chart %v has %d messages and %d chatters, want %d and %d (err=%v)", label, bucket, m, c, messages, chatters, err)
	}
	return nil
}

func (w *streamWarm) expectSettled(label string) error {
	if n, err := w.activities.CountDocuments(w.ctx, bson.M{"processed": false}); err != nil || n != 0 {
		return fmt.Errorf("%s: %d rows unprocessed (err=%v)", label, n, err)
	}
	st, err := activityFindRaw(w.ctx, w.states, bson.M{"_id": activity.ProjectorStateID})
	if err != nil {
		return err
	}
	if lu, err := activityMustDateTime(st, label, "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("%s: lease not released (%v, err=%v)", label, lu, err)
	}
	return activityMustAbsent(st, label, "active")
}

// A warm message costs one read and one ordered write; an idle poll one read.
func (w *streamWarm) checkCounts() error {
	p := activity.NewStreamProjector(w.env, 500)
	if _, cmds, err := w.pass(p); err != nil || len(cmds) != 4 {
		return fmt.Errorf("cold empty pass: %q (err=%v)", cmds, err)
	}
	want := []string{"find " + activity.CollActivity, "bulkWrite"}
	for i, actor := range []string{"warm-a", "warm-a", "warm-b"} {
		if _, err := w.chat(10, w.exp, actor); err != nil {
			return err
		}
		out, cmds, err := w.pass(p)
		if err != nil || out.Events != 1 || out.Ready || !slices.Equal(cmds, want) {
			return fmt.Errorf("warm message %d: %+v %q, want %q (err=%v)", i, out, cmds, want, err)
		}
	}
	for i := range 40 {
		if out, cmds, err := w.pass(p); err != nil || out.Events != 0 || !slices.Equal(cmds, want[:1]) {
			return fmt.Errorf("idle poll %d: %q (err=%v)", i, cmds, err)
		}
	}
	st, err := activityFindRaw(w.ctx, w.states, bson.M{"_id": activity.ProjectorStateID})
	if err != nil {
		return err
	}
	if seq, err := activityMustInt64(st, "warm state", "seq"); err != nil || seq != 3 {
		return fmt.Errorf("warm checkpoint %d (err=%v)", seq, err)
	}
	if err := w.expectSettled("warm"); err != nil {
		return err
	}
	return w.expectChart("warm", 0, 3, 2)
}

// A restarted worker does not know which receipts exist: a returning chatter
// stops the warm write before any chart and the batch completes once.
func (w *streamWarm) checkRestart() error {
	p := activity.NewStreamProjector(w.env, 500)
	if _, _, err := w.pass(p); err != nil {
		return err
	}
	if _, err := w.chat(20, w.exp, "warm-a", "warm-c"); err != nil {
		return err
	}
	if out, _, err := w.pass(p); err != nil || out.Events != 2 {
		return fmt.Errorf("restart batch %+v (err=%v)", out, err)
	}
	if err := w.expectSettled("restart"); err != nil {
		return err
	}
	return w.expectChart("restart", 0, 5, 3)
}

func (w *streamWarm) validator(rule bson.M) error {
	return w.s.DB.RunCommand(w.ctx, bson.D{{Key: "collMod", Value: activity.CollActivity}, {Key: "validator", Value: rule}}).Err()
}

// The acknowledgement fails after the receipt and charts were written: the
// batch stays persisted and a fresh process replays it without counting twice.
func (w *streamWarm) checkFailedAck() error {
	p := activity.NewStreamProjector(w.env, 500)
	if _, _, err := w.pass(p); err != nil {
		return err
	}
	if err := w.validator(bson.M{"processed": false}); err != nil {
		return err
	}
	if _, err := w.chat(30, w.exp, "warm-d"); err != nil {
		return err
	}
	_, _, failed := w.pass(p)
	if err := w.validator(bson.M{}); err != nil {
		return err
	}
	if failed == nil {
		return errors.New("unnoticed acknowledgement failure")
	}
	st, err := activityFindRaw(w.ctx, w.states, bson.M{"_id": activity.ProjectorStateID})
	if err != nil {
		return err
	}
	if ids, err := activityMustArray(st, "failed state", "active", "ids"); err != nil || len(ids) != 1 {
		return fmt.Errorf("failed batch not kept (err=%v)", err)
	}
	if lu, err := activityMustDateTime(st, "failed state", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("failed pass kept its lease (err=%v)", err)
	}
	if err := w.expectChart("partial", 0, 6, 4); err != nil {
		return err
	}
	if out, _, err := w.pass(activity.NewStreamProjector(w.env, 500)); err != nil || out.Events != 1 || !out.Ready {
		return fmt.Errorf("replay %+v (err=%v)", out, err)
	}
	if err := w.expectSettled("replay"); err != nil {
		return err
	}
	return w.expectChart("replay", 0, 6, 4)
}

// The source rows were acknowledged but the batch was not cleared.
func (w *streamWarm) checkAckBeforeClear() error {
	ids, err := w.chat(40, w.exp, "warm-a")
	if err != nil {
		return err
	}
	p := activity.NewStreamProjector(w.env, 500)
	if out, _, err := w.pass(p); err != nil || out.Events != 1 {
		return fmt.Errorf("ack batch %+v (err=%v)", out, err)
	}
	st, err := activityFindRaw(w.ctx, w.states, bson.M{"_id": activity.ProjectorStateID})
	if err != nil {
		return err
	}
	seq, err := activityMustInt64(st, "ack state", "seq")
	if err != nil {
		return err
	}
	if _, err := w.states.UpdateOne(w.ctx, bson.M{"_id": activity.ProjectorStateID},
		bson.M{"$set": bson.M{"active": bson.M{"seq": seq, "ids": ids}, "leaseUntil": time.UnixMilli(0).UTC()}}); err != nil {
		return err
	}
	if out, _, err := w.pass(activity.NewStreamProjector(w.env, 500)); err != nil || out.Events != 1 {
		return fmt.Errorf("ack-before-clear replay %+v (err=%v)", out, err)
	}
	if err := w.expectSettled("ack-before-clear"); err != nil {
		return err
	}
	return w.expectChart("ack-before-clear", 0, 7, 4)
}

// A persisted batch may load in any order; labels and receipt expiry follow
// event time, here opposite to id order.
func (w *streamWarm) checkReplayOrder() error {
	st, err := activityFindRaw(w.ctx, w.states, bson.M{"_id": activity.ProjectorStateID})
	if err != nil {
		return err
	}
	seq, err := activityMustInt64(st, "order state", "seq")
	if err != nil {
		return err
	}
	emote := func(label string) bson.M {
		return bson.M{"actor": "warm-e", "actorLabel": "warm-e", "emotes": bson.A{bson.M{"key": "warm:1", "label": label, "count": 1}}}
	}
	late := w.exp.Add(time.Hour)
	if _, err := w.activities.InsertMany(w.ctx, []any{
		activityStreamDoc("warm-z-early", streamWarmChannel, w.sess, w.base.Add(10*time.Minute), 900, "message", w.exp, emote("First")),
		activityStreamDoc("warm-a-late", streamWarmChannel, w.sess, w.base.Add(11*time.Minute), 901, "message", late, emote("Second")),
	}); err != nil {
		return err
	}
	if _, err := w.states.UpdateOne(w.ctx, bson.M{"_id": activity.ProjectorStateID}, bson.M{"$set": bson.M{
		"seq": seq + 1, "active": bson.M{"seq": seq + 1, "ids": bson.A{"warm-a-late", "warm-z-early"}}, "leaseUntil": time.UnixMilli(0).UTC()}}); err != nil {
		return err
	}
	if out, _, err := w.pass(activity.NewStreamProjector(w.env, 500)); err != nil || out.Events != 2 {
		return fmt.Errorf("ordered replay %+v (err=%v)", out, err)
	}
	rank, err := activityFindRaw(w.ctx, w.aggregates, bson.M{"_id": activitySHA256JSON(streamWarmChannel, w.sess.Hex(), "rank", "emote", "warm:1", "", -1)})
	if err != nil {
		return err
	}
	if label, err := activityMustString(rank, "ordered rank", "label"); err != nil || label != "First" {
		return fmt.Errorf("replayed label %q, want First (err=%v)", label, err)
	}
	receipt, err := activityFindRaw(w.ctx, w.aggregates, bson.M{"_id": activitySHA256JSON(streamWarmChannel, w.sess.Hex(), "distinct", "warm-e", 3)})
	if err != nil {
		return err
	}
	if at, err := activityMustDateTime(receipt, "ordered receipt", "expiresAt"); err != nil || !at.Equal(late) {
		return fmt.Errorf("replayed receipt expiry %v, want the later row's %v (err=%v)", at, late, err)
	}
	if first, err := activityMustInt64(receipt, "ordered receipt", "firstSeq"); err != nil || first != seq+1 {
		return fmt.Errorf("replayed receipt firstSeq %d (err=%v)", first, err)
	}
	return w.expectSettled("ordered replay")
}

// A remembered receipt about to expire is not trusted.
func (w *streamWarm) checkNearExpiry() error {
	p := activity.NewStreamProjector(w.env, 500)
	if _, _, err := w.pass(p); err != nil {
		return err
	}
	for i, exp := range []time.Time{time.Now().Add(90 * time.Second), w.exp} {
		if _, err := w.chat(1200, exp, "warm-f"); err != nil {
			return err
		}
		if out, _, err := w.pass(p); err != nil || out.Events != 1 {
			return fmt.Errorf("near-expiry message %d: %+v (err=%v)", i, out, err)
		}
	}
	return w.expectChart("near expiry", 4, 2, 1)
}

// 505 new chatters drain as 500 then 5; returning chatters add none.
func (w *streamWarm) checkBurst() error {
	w.sess = bson.NewObjectID()
	actors := make([]string, 505)
	for i := range actors {
		actors[i] = fmt.Sprintf("burst-%03d", i)
	}
	insert := func(actors []string) error {
		for i := range 2 {
			var group []string
			for j := i; j < len(actors); j += 2 {
				group = append(group, actors[j])
			}
			if _, err := w.chat(float64(300*i+1), w.exp, group...); err != nil {
				return err
			}
		}
		return nil
	}
	p := activity.NewStreamProjector(w.env, 500)
	if _, _, err := w.pass(p); err != nil {
		return err
	}
	if err := insert(actors); err != nil {
		return err
	}
	for _, want := range []core.Outcome{{Events: 500, Ready: true}, {Events: 5}} {
		if out, _, err := w.pass(p); err != nil || out.Events != want.Events || out.Ready != want.Ready {
			return fmt.Errorf("burst pass %+v, want %+v (err=%v)", out, want, err)
		}
	}
	if err := errors.Join(w.expectChart("burst", 0, 253, 253), w.expectChart("burst", 1, 252, 252)); err != nil {
		return err
	}
	if err := insert(actors[:500]); err != nil {
		return err
	}
	if out, _, err := w.pass(p); err != nil || out.Events != 500 || out.Ready {
		return fmt.Errorf("returning burst %+v (err=%v)", out, err)
	}
	if err := w.expectSettled("burst"); err != nil {
		return err
	}
	return errors.Join(w.expectChart("returning burst", 0, 503, 253), w.expectChart("returning burst", 1, 502, 252))
}

// The worker loop reacts to a real Go capture through the wake hint. A
// duplicate, skipped or rejected capture sends none.
func (w *streamWarm) checkWake() error {
	w.sess = bson.NewObjectID()
	sub := w.s.Redis.Subscribe(w.ctx, activity.StreamWakeChannel)
	defer sub.Close()
	if _, err := sub.Receive(w.ctx); err != nil {
		return err
	}
	hints := sub.Channel()
	cache := core.MapVars{"DRAGONFLY_HOST": "redis"}
	env := &core.Env{Mongo: w.env.Mongo, Redis: w.env.Redis, Clock: streamSlowClock{}, Log: streamQuietLog{}, Vars: cache}
	running, stop := context.WithCancel(w.ctx)
	defer stop()
	rt, err := streamactivity.Spec(env).Setup(running)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for running.Err() == nil {
			out, err := rt.Pass(running)
			var d time.Duration
			if err != nil {
				d = rt.Delay(nil)
			} else {
				d = rt.Delay(&out)
			}
			if d > 0 {
				_ = env.Clock.Sleep(running, d)
			}
		}
	}()
	defer func() {
		stop()
		<-done
		_ = rt.Close(context.WithoutCancel(w.ctx))
	}()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		subs, err := w.s.Redis.PubSubNumSub(w.ctx, activity.StreamWakeChannel).Result()
		if err == nil && subs[activity.StreamWakeChannel] >= 2 {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("the worker never subscribed to wake hints")
		}
	}
	time.Sleep(100 * time.Millisecond) // the pass after subscribing ends; the next poll is 20 s away

	producer := &core.Env{Mongo: w.env.Mongo, Redis: w.env.Redis, Clock: core.RealClock{}, Log: streamQuietLog{}, Vars: cache}
	defer func() { _ = activity.CloseStreamWakes(context.WithoutCancel(w.ctx), producer) }()
	in := activity.CaptureInput{ChannelID: streamWarmChannel, EventID: "warm-wake", Kind: "follow", Actor: "warm-w",
		Session: &activity.SessionRef{ID: w.sess, StartedAt: time.Now().Add(-time.Hour)}}
	began := time.Now()
	if err := activity.CaptureStreamActivity(w.ctx, producer, in); err != nil {
		return err
	}
	id := activitySHA256JSON(streamWarmChannel, "follow", "warm-wake")
	for {
		if row, err := activityFindRaw(w.ctx, w.activities, bson.M{"_id": id}); err == nil {
			if projected, _ := activityMustBool(row, "woken row", "processed"); projected {
				break
			}
		}
		if time.Since(began) > time.Second {
			return errors.New("a captured row was not projected within 1 s of its wake hint")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case msg := <-hints:
		if msg.Payload != "1" {
			return errors.New("wake hint payload must be 1")
		}
	case <-time.After(time.Second):
		return errors.New("no wake hint for a new row")
	}
	time.Sleep(50 * time.Millisecond) // the woken pass ends
	w.commands()
	if err := activity.CaptureStreamActivity(w.ctx, producer, in); err != nil {
		return fmt.Errorf("duplicate capture: %w", err)
	}
	old := in
	old.EventID, old.OccurredAt = "warm-old", time.Now().Add(-100*24*time.Hour)
	if err := activity.CaptureStreamActivity(w.ctx, producer, old); err != nil {
		return fmt.Errorf("skipped capture: %w", err)
	}
	if err := w.validator(bson.M{"kind": "follow"}); err != nil {
		return err
	}
	rejected := in
	rejected.EventID, rejected.Kind = "warm-rejected", "message"
	failed := activity.CaptureStreamActivity(w.ctx, producer, rejected)
	if err := w.validator(bson.M{}); err != nil {
		return err
	}
	if failed == nil {
		return errors.New("a rejected capture reported success")
	}
	select {
	case <-hints:
		return errors.New("a duplicate, skipped or rejected capture sent a wake hint")
	case <-time.After(300 * time.Millisecond):
	}
	for _, c := range w.commands() {
		if c == "find "+activity.CollActivity {
			return errors.New("the worker ran a pass without a wake hint")
		}
	}
	return nil
}

// Reject one subset of a burst while the others can acknowledge their rows.
// A restart must replay the entire checkpoint, including the completed rows.
func (w *streamWarm) checkPartialAck() error {
	w.sess = bson.NewObjectID()
	p := activity.NewStreamProjector(w.env, 500)
	if _, _, err := w.pass(p); err != nil {
		return err
	}
	actors := make([]string, 128)
	for i := range actors {
		actors[i] = fmt.Sprintf("partial-%03d", i)
	}
	ids, err := w.chat(20, w.exp, actors...)
	if err != nil {
		return err
	}
	if err := w.validator(bson.M{"_id": bson.M{"$ne": ids[32]}}); err != nil {
		return err
	}
	_, _, failure := w.pass(p)
	if err := w.validator(bson.M{}); err != nil {
		return err
	}
	if failure == nil {
		return errors.New("missed partial acknowledgement failure")
	}
	n, err := w.activities.CountDocuments(w.ctx, bson.M{"session_id": w.sess, "processed": true})
	if err != nil || n == 0 || n >= int64(len(ids)) {
		return fmt.Errorf("expected a partial acknowledgement, got %d: %v", n, err)
	}
	if err := w.expectChart("partial burst", 0, 128, 128); err != nil {
		return err
	}
	out, _, err := w.pass(activity.NewStreamProjector(w.env, 500))
	if err != nil || out.Events != len(ids) || !out.Ready {
		return fmt.Errorf("partial burst replay %+v: %v", out, err)
	}
	return errors.Join(w.expectChart("after replay", 0, 128, 128), w.expectSettled("partial burst replay"))
}

// An actor can have an emote aggregate from an earlier bucket even when
// both receipts in the current batch are new. The actor insert then fails
// after the chart was updated. Reconcile this sequence exactly once and
// preserve the receipt cache for other active chatters.
func (w *streamWarm) checkReturningActor() error {
	w.sess = bson.NewObjectID()
	emote := func(id string, offset float64) error {
		w.n++
		_, err := w.activities.InsertOne(w.ctx, activityStreamDoc(id, streamWarmChannel, w.sess, w.base.Add(time.Duration(w.n)*time.Millisecond), offset, "message", w.exp,
			bson.M{"actor": "returning", "emotes": bson.A{bson.M{"key": "e", "label": "Again", "count": 1}}}))
		return err
	}
	if err := emote("before-restart", 5); err != nil {
		return err
	}
	if _, _, err := w.pass(activity.NewStreamProjector(w.env, 500)); err != nil {
		return err
	}
	p := activity.NewStreamProjector(w.env, 500)
	if _, err := w.chat(310, w.exp, "cached"); err != nil {
		return err
	}
	if _, _, err := w.pass(p); err != nil {
		return err
	}
	if _, err := w.chat(320, w.exp, "new"); err != nil {
		return err
	}
	if err := emote("after-restart", 325); err != nil {
		return err
	}
	if out, cmds, err := w.pass(p); err != nil || out.Events != 2 || len(cmds) <= 2 {
		return fmt.Errorf("actor conflict not recovered: %+v %q %v", out, cmds, err)
	}
	if err := w.expectChart("actor recovery", 1, 3, 3); err != nil {
		return err
	}
	if n, err := w.aggregates.CountDocuments(w.ctx, bson.M{"session_id": w.sess, "scope": "actor", "actor": "returning", "count": 2}); err != nil || n != 1 {
		return fmt.Errorf("actor count after duplicate: %d %v", n, err)
	}
	if _, err := w.chat(340, w.exp, "cached"); err != nil {
		return err
	}
	if out, cmds, err := w.pass(p); err != nil || out.Events != 1 || len(cmds) != 2 {
		return fmt.Errorf("unrelated chatter cache evicted: %+v %q %v", out, cmds, err)
	}
	return w.expectChart("actor cache", 1, 4, 3)
}

// A second projector commits between the first one's idle poll and claim.
// The stale claim must stop the ordered write before any effects, then retry.
func (w *streamWarm) checkStaleClaim() error {
	w.sess = bson.NewObjectID()
	p := activity.NewStreamProjector(w.env, 500)
	if _, _, err := w.pass(p); err != nil {
		return err
	}
	if _, err := w.chat(20, w.exp, "first"); err != nil {
		return err
	}
	if _, _, err := w.pass(activity.NewStreamProjector(w.env, 500)); err != nil {
		return err
	}
	ids, err := w.chat(30, w.exp, "second")
	if err != nil {
		return err
	}
	if out, cmds, err := w.pass(p); err != nil || !out.Ready || out.Events != 0 || !slices.Contains(cmds, "bulkWrite") {
		return fmt.Errorf("stale claim did not request retry: %+v %q %v", out, cmds, err)
	}
	if n, err := w.activities.CountDocuments(w.ctx, bson.M{"_id": ids[0], "processed": false}); err != nil || n != 1 {
		return fmt.Errorf("stale claim left %d pending: %v", n, err)
	}
	if err := w.expectChart("stale claim", 0, 1, 1); err != nil {
		return err
	}
	if out, _, err := w.pass(p); err != nil || out.Events != 1 {
		return fmt.Errorf("stale claim retry: %+v %v", out, err)
	}
	return errors.Join(w.expectChart("claim retry", 0, 2, 2), w.expectSettled("claim retry"))
}
