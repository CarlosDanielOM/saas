package roulettecompletion

import (
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const channels = "roulette_channels"

func TestEntry(t *testing.T) {
	wt.Entry(t, Run, "roulette-completion: durable Mongo deadlines, no external providers", "roulette-worker", true)
}

func TestReadinessIgnoresChangedCountAndStopsOnStaleDeadline(t *testing.T) {
	r := wt.New(t)
	now := r.Now().UnixMilli()
	// The first channel was settled by another writer. The second pass
	// settles a hide deadline and encounters a stale index entry.
	cmds := r.Script(t,
		wt.Find(channels, bson.M{"_id": "a"}), wt.Find(channels, bson.M{"dueAt": nil}), wt.Find(channels, bson.M{"_id": "b"}),
		wt.Find(channels, bson.M{"_id": "b"}, bson.M{"_id": "c"}),
		wt.Find(channels, bson.M{"revision": 7, "dueAt": now, "state": bson.M{"visible": true, "hideAt": now}}),
		wt.Update(channels), wt.Find(channels, bson.M{"dueAt": now}))
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	if cmds[0].Lookup("limit").AsInt64() != 100 || cmds[0].Lookup("filter", "dueAt", "$lte").AsInt64() != now ||
		cmds[2].Lookup("limit").AsInt64() != 1 {
		t.Fatalf("due query %v, readiness %v", cmds[0], cmds[2])
	}
	write := cmds[5].Lookup("updates", "0").Document()
	if write.Lookup("q", "_id").StringValue() != "b" || write.Lookup("q", "revision").AsInt64() != 7 ||
		write.Lookup("u", "$set", "state", "visible").Boolean() || write.Lookup("u", "$set", "dueAt").Type != bson.TypeNull {
		t.Fatalf("hide compare-and-set %v", write)
	}
	r.Check(t, "worker/roulette_completion.batch_channels", wt.Sample{Outcome: "idle"}, wt.Sample{Value: 1, Outcome: "ok"})
	r.Sleeps(t, time.Second)
	r.Watchdogs(t, 20*time.Second, 3)
}

func TestStorageFailureExitsForSupervisor(t *testing.T) {
	r := wt.New(t)
	r.Script(t, wt.Find(channels, bson.M{"_id": "a"}), wt.Fail("find", channels))
	if err := Run(r.Ctx, r.Env); !errors.Is(err, core.ErrPassFailed) {
		t.Fatalf("error %v", err)
	}
	r.Check(t, "worker/roulette_completion.batch_channels", wt.Sample{Outcome: "error"})
	r.Sleeps(t)
}
