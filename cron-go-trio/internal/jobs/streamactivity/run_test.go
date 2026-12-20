package streamactivity

import (
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	activities = "stream_activities"
	states     = "stream_activity_states"
	aggregates = "stream_activity_aggregates"
)

func TestEntry(t *testing.T) {
	wt.Entry(t, Run, "Stream activity: bounded 500-event batches", "stream-activity", true)
}

func TestProbeThenBoundedPass(t *testing.T) {
	r := wt.New(t, "--once")
	cmds := r.Script(t, wt.Find(activities, bson.M{"occurredAt": r.Now().Add(-3456 * time.Millisecond)}),
		wt.Find(states, bson.M{"seq": 42, "active": bson.M{"ids": bson.A{"α", "β"}}}),
		wt.Update(states), wt.Claim(states, bson.M{"_id": "projector-v1", "seq": 42}), wt.Find(activities), wt.Update(states))
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	// One row past the batch tells whether more are waiting.
	if cmds[4].Lookup("limit").AsInt64() != 501 || cmds[4].Lookup("filter", "processed").Boolean() ||
		cmds[4].Lookup("filter", "expiresAt", "$gt").DateTime() != r.Now().UnixMilli() {
		t.Fatalf("pending activity query %v", cmds[4])
	}
	for name, value := range map[string]float64{"health_query": 1, "pending_work": 1, "oldest_pending_age_ms": 3456, "checkpoint_seq": 42, "active_batch_events": 2} {
		r.Check(t, "worker/stream_activity."+name, wt.Sample{Value: value})
	}
	r.Check(t, "worker/stream_activity.batch_events", wt.Sample{Outcome: "idle"})
	r.Sleeps(t)
}

func TestProbeFailureDoesNotMaskFatalProjectionFailure(t *testing.T) {
	r := wt.New(t)
	r.Script(t, wt.Fail("find", activities), wt.Fail("update", states))
	if err := Run(r.Ctx, r.Env); !errors.Is(err, core.ErrPassFailed) {
		t.Fatalf("error %v", err)
	}
	r.Check(t, "worker/stream_activity.health_errors", wt.Sample{Value: 1, Outcome: "error"})
	r.Check(t, "worker/stream_activity.pending_work")
	r.Check(t, "worker/stream_activity.batch_events", wt.Sample{Outcome: "error"})
	r.Sleeps(t)
}

func TestResumeCheckpointDrainsImmediatelyThenResetsIdlePoll(t *testing.T) {
	r := wt.New(t)
	r.StopAfter = 3
	cmds := r.Script(t, wt.Find(activities), wt.Find(states),
		wt.Update(states), wt.Claim(states, nil),
		wt.Update(states), wt.Claim(states, nil),
		wt.Update(states), wt.Claim(states, bson.M{"_id": "projector-v1", "seq": 12, "active": bson.M{"ids": bson.A{"e"}, "seq": 12}}),
		wt.Find(activities, bson.M{"_id": "e", "channelID": "7", "kind": "follow", "occurredAt": r.Now(), "expiresAt": r.Now().Add(time.Hour)}),
		wt.Find(states, bson.M{"_id": "projector-v1"}), wt.Find(aggregates), wt.Insert(aggregates), wt.ClientBulk(3),
		// Warm after the replay: an idle poll is one read and no write.
		wt.Find(activities))
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	if cmds[11].Lookup("documents", "0", "lastSeq").AsInt64() != 12 || cmds[11].Lookup("documents", "0", "follows").AsInt64() != 1 ||
		cmds[11].Lookup("documents", "1", "scope").StringValue() != "summary" {
		t.Fatalf("checkpoint replay %v", cmds[11])
	}
	if !cmds[12].Lookup("ordered").Boolean() || cmds[12].Lookup("errorsOnly").Boolean() ||
		!cmds[12].Lookup("ops", "0", "upsert").Boolean() || cmds[12].Lookup("ops", "0", "filter", "active.seq").AsInt64() != 12 ||
		!cmds[12].Lookup("ops", "1", "updateMods", "$set", "processed").Boolean() || cmds[12].Lookup("ops", "1", "multi").Boolean() || cmds[12].Lookup("ops", "1", "filter", "_id").StringValue() != "e" {
		t.Fatalf("acknowledgement %v", cmds[12])
	}
	idle := wt.Sample{Outcome: "idle"}
	r.Check(t, "worker/stream_activity.batch_events", idle, idle, wt.Sample{Value: 1, Outcome: "ok"}, idle)
	r.Sleeps(t, time.Second, 2*time.Second, time.Second)
}
