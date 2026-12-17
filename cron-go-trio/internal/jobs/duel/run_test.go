package duel

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	wt "dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	widgets  = "duel_widgets"
	restores = "duel_moderator_restores"
)

func TestEntry(t *testing.T) {
	wt.Entry(t, Run, "duel: durable battle deadlines, winner announcements and moderator restoration", "duel-completion", false)
}

func TestOnceExpiresClaimedChallengeBeforeCheckingRestores(t *testing.T) {
	r := wt.New(t, "--once")
	now := r.Now().UnixMilli()
	cmds := r.Script(t,
		wt.Find(widgets, bson.M{"_id": "1"}, bson.M{"_id": "2"}),
		wt.Claim(widgets, nil), // lost the race for the first channel
		wt.Claim(widgets, bson.M{"_id": "2", "leaseUntil": now + 30000, "challenge": bson.M{"id": "試合", "expiresAt": now}}),
		wt.Update(widgets), wt.Update(widgets), wt.Find(restores))
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []bson.Raw{cmds[0], cmds[5]} {
		if cmd.Lookup("limit").AsInt64() != 10 || cmd.Lookup("filter", "dueAt", "$lte").AsInt64() != now ||
			cmd.Lookup("filter", "leaseUntil", "$lte").AsInt64() != now {
			t.Errorf("unbounded due query %v", cmd)
		}
	}
	if cmds[2].Lookup("update", "$set", "leaseUntil").AsInt64() != now+30000 {
		t.Fatalf("claim %v", cmds[2])
	}
	expire := cmds[3].Lookup("updates", "0").Document()
	if expire.Lookup("q", "challenge.id").StringValue() != "試合" || expire.Lookup("u", "$set", "challenge").Type != bson.TypeNull ||
		expire.Lookup("u", "$set", "dueAt").Type != bson.TypeNull || cmds[4].Lookup("updates", "0", "u", "$set", "leaseUntil").AsInt64() != 0 {
		t.Fatalf("expire %v, release %v", expire, cmds[4])
	}
	r.Sleeps(t)
}

func TestPollThenPropagateRestoreStorageError(t *testing.T) {
	r := wt.New(t, "--once=false")
	r.StopAfter = 2
	r.Script(t, wt.Find(widgets), wt.Find(restores), wt.Find(widgets), wt.Fail("find", restores))
	var failure mongo.CommandError
	if err := Run(r.Ctx, r.Env); !errors.As(err, &failure) || failure.Code != 2 {
		t.Fatalf("error %v", err)
	}
	r.Sleeps(t, 500*time.Millisecond)
}

// A failed result write leaves the run due. Its announcement and timeout
// receipts survive the retry. Only the successful completion emits ended.
func TestRetryResultAndFlushEndedWidgetOnStop(t *testing.T) {
	r := wt.New(t)
	r.StopAfter = 2
	now := r.Now().UnixMilli()
	row := bson.M{"_id": "7", "leaseUntil": now + 30000, "run": bson.M{
		"id": "round", "mode": "overlay", "endsAt": now, "challenger": "猫", "opponent": "luz", "winner": "left",
		"announcementAttempted": true, "timeoutAttempted": true,
	}}
	cmds := r.Script(t, wt.Find(widgets, bson.M{"_id": "7"}), wt.Claim(widgets, row),
		wt.Fail("insert", "duel_results"), wt.Update(widgets), wt.Find(restores),
		wt.Find(widgets, bson.M{"_id": "7"}), wt.Claim(widgets, row),
		wt.Insert("duel_results"), wt.Update(widgets), wt.Update(widgets), wt.Find(restores))
	var published []redis.Cmder
	r.Cache(t, func(cmd redis.Cmder) error { published = append(published, cmd); return nil })
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	if cmds[3].Lookup("updates", "0", "u", "$set", "leaseUntil").AsInt64() != 0 ||
		cmds[8].Lookup("updates", "0", "q", "run.completedAt").Type != bson.TypeNull ||
		cmds[8].Lookup("updates", "0", "u", "$inc", "statsRevision").AsInt64() != 1 {
		t.Fatalf("release %v, completion %v", cmds[3], cmds[8])
	}
	if len(published) != 1 || published[0].Name() != "publish" || published[0].Args()[1] != "widget-feed" {
		t.Fatalf("widget publications %v", published)
	}
	var event struct {
		Channel, Type string
		Data          struct{ ID, Phase, Winner string }
	}
	message, ok := published[0].Args()[2].(string)
	if !ok {
		t.Fatalf("unexpected widget message type %T", published[0].Args()[2])
	}
	if err := json.Unmarshal([]byte(message), &event); err != nil || event.Channel != "7" || event.Type != "duel" ||
		event.Data.ID != "round" || event.Data.Phase != "ended" || event.Data.Winner != "猫" {
		t.Fatalf("event %+v, error %v", event, err)
	}
	r.Sleeps(t, 500*time.Millisecond, 500*time.Millisecond)
}
