package followdefenseactions

import (
	"testing"
	"time"

	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	controls = "follow_defense_controls"
	actions  = "follow_defense_actions"
)

func TestEntry(t *testing.T) {
	wt.Entry(t, Run, `{"worker":"follow-defense-actions","initialRequestsPerSecond":5,"maximumRequestsPerSecond":10,"adaptivePacing":true,"deadlineMinutes":60}`, "follow-defense-actions", false)
}

func TestOnceLogsTickFailureButExitsCleanly(t *testing.T) {
	r := wt.New(t, "--once")
	r.Script(t, wt.Fail("update", controls))
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	entries := r.Log.Entries("error")
	if len(entries) != 1 || entries[0].Message != "Follow defense action tick failed" || r.Out.String() != "Follow defense action worker ready\n" {
		t.Fatalf("stdout %q, logs %v", r.Out.String(), entries)
	}
	r.Sleeps(t)
	r.Watchdogs(t, 40*time.Second, 1)
}

func TestRetryContentionAndAuditCadence(t *testing.T) {
	r := wt.New(t)
	// A failed pass waits the default 250 ms. While another executor owns
	// the lease, poll every 50 ms but reconcile only once per second.
	r.StopAfter = 22
	steps := []wt.Step{wt.Fail("update", controls)}
	sleeps := []time.Duration{250 * time.Millisecond}
	for i := 0; i <= 20; i++ {
		steps = append(steps, wt.Update(controls), wt.Claim(controls, nil))
		if i == 0 || i == 20 {
			steps = append(steps, wt.Find(actions))
		}
		sleeps = append(sleeps, 50*time.Millisecond)
	}
	cmds := r.Script(t, steps...)
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	if len(r.Log.Entries("error")) != 1 || !cmds[3].Lookup("filter", "auditPending").Boolean() ||
		cmds[3].Lookup("limit").AsInt64() != 100 {
		t.Fatalf("audit %v logs %v", cmds[3], r.Log.Entries(""))
	}
	r.Sleeps(t, sleeps...)
}

func TestBusyCancelledBanReleasesLeaseAndPollsAfterTwentyMilliseconds(t *testing.T) {
	r := wt.New(t)
	now := r.Now()
	// Automatic protection bans are cancelled locally. They still consume
	// one tick, with no second claim, provider call or authorization lookup.
	cmds := r.Script(t, wt.Update(controls), wt.Claim(controls, bson.M{"leaseToken": "lease", "lockedUntil": now.Add(time.Minute)}),
		wt.Update(actions), wt.Find(controls, bson.M{"_id": "a"}, bson.M{"_id": "b"}),
		wt.Claim(actions, bson.M{"_id": "job", "channelID": "a", "kind": "ban", "mode": "protection", "authorization": "automatic", "expiresAt": now.Add(time.Hour)}),
		wt.Update(controls), wt.Find("follow_defense_settings"), wt.Update(actions), wt.Update(controls), wt.Find(actions))
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	if cmds[1].Lookup("update", "$set", "lockedUntil").DateTime() != now.Add(time.Minute).UnixMilli() ||
		cmds[3].Lookup("limit").AsInt64() != 25 || cmds[4].Lookup("query", "channelID").StringValue() != "a" {
		t.Fatalf("lease %v, channels %v, claim %v", cmds[1], cmds[3], cmds[4])
	}
	cancel := cmds[7].Lookup("updates", "0").Document()
	if cancel.Lookup("q", "leaseToken").StringValue() != "lease" || cancel.Lookup("u", "$set", "status").StringValue() != "cancelled" ||
		cmds[8].Lookup("updates", "0", "u", "$set", "lockedUntil").DateTime() != 0 || len(r.Log.Entries("error")) != 0 {
		t.Fatalf("cancel %v, release %v, logs %v", cancel, cmds[8], r.Log.Entries(""))
	}
	r.Sleeps(t, 20*time.Millisecond)
}
