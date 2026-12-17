package dashboardactivity

import (
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	states    = "stream_activity_states"
	summaries = "dashboard_activity_summaries"
	insights  = "dashboard_insights"
)

func TestEntry(t *testing.T) {
	wt.Entry(t, Run, "Dashboard activity: bounded metadata batches and cached 7/30-day ranks", "dashboard-activity", true)
}

func TestOnceBoundsProjectionAndSkipsReadiness(t *testing.T) {
	r := wt.New(t, "--once")
	cmds := r.Script(t, wt.Update(states), wt.Claim(states, bson.M{"_id": "dashboard-daily-v1"}),
		wt.Find("stream_activities"), wt.Update(states), wt.Claim(summaries, nil), wt.Claim(insights, nil))
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	if cmds[2].Lookup("limit").AsInt64() != 500 || cmds[2].Lookup("filter", "dashboardProcessed").Type != bson.TypeNull {
		t.Fatalf("pending activity query %v", cmds[2])
	}
	r.Check(t, "worker/dashboard_activity.batch_events", wt.Sample{Outcome: "idle"})
	r.Sleeps(t)
	r.Watchdogs(t, 40*time.Second, 2)
}

// Another writer holds the projection lease. A due rank or insight still
// warrants another pass, even though no event was projected this time.
func TestRetryAndDrainBothQueues(t *testing.T) {
	r := wt.New(t)
	r.StopAfter = 2
	poll := func(summary, insight bool) []wt.Step {
		steps := []wt.Step{wt.Update(states), wt.Claim(states, nil), wt.Claim(summaries, nil), wt.Claim(insights, nil),
			wt.Find(states, bson.M{"leaseUntil": r.Now().Add(time.Minute)})}
		if summary {
			return append(steps, wt.Find(summaries, bson.M{"_id": "rank"}))
		}
		steps = append(steps, wt.Find(summaries))
		if insight {
			return append(steps, wt.Find(insights, bson.M{"_id": "report"}))
		}
		return append(steps, wt.Find(insights))
	}
	steps := []wt.Step{wt.Fail("update", states)}
	steps = append(steps, poll(true, false)...)
	steps = append(steps, poll(false, true)...)
	steps = append(steps, poll(false, false)...)
	r.Script(t, steps...)
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	r.Sleeps(t, time.Second, time.Second)
	idle := wt.Sample{Outcome: "idle"}
	r.Check(t, "worker/dashboard_activity.batch_events", wt.Sample{Outcome: "error"}, idle, idle, idle)
}

func TestOnceReturnsProjectionError(t *testing.T) {
	r := wt.New(t, "--once")
	r.Script(t, wt.Fail("update", states))
	if err := Run(r.Ctx, r.Env); !errors.Is(err, core.ErrPassFailed) {
		t.Fatalf("error %v", err)
	}
	r.Sleeps(t)
}
