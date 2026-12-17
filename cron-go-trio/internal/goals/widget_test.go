package goals

import (
	"errors"
	"testing"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/widgetfeed"
	wt "dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestProjectionRefreshAfterAllContributions(t *testing.T) {
	r := wt.New(t)
	state := bson.M{"goals": bson.A{bson.M{"id": "a", "metric": "follows"}, bson.M{"id": "b", "metric": "follows"}}}
	cmds := r.Script(t, wt.Find("channel_goals", state), wt.Update("goal_contributions"), wt.Update("goal_contributions"),
		wt.Find("channel_goals", state), wt.Update("goal_contributions"), wt.Fail("update", "goal_contributions"))
	var calls int
	r.Cache(t, func(cmd redis.Cmder) error {
		calls++
		if cmds[2] == nil || cmd.Name() != "publish" || cmd.Args()[1] != "widget-feed" ||
			cmd.Args()[2] != `{"channel":"42","type":"session.refresh","data":{},"timestamp":1800000000000}` {
			t.Errorf("premature or incorrect refresh %v", cmd)
		}
		return errors.New("cache unavailable")
	})
	e := domain.Event{Source: "twitch-eventsub", Type: "channel.follow.received", ChannelID: "42", EventKey: "follow",
		OccurredAt: r.Now(), JournaledAt: r.Now(), ExpiresAt: r.Now().Add(time.Hour), Payload: bson.M{"event": bson.M{}}}
	ctx, flush := widgetfeed.WithPending(r.Ctx)
	if err := Channel(ctx, r.Env, e); err != nil {
		t.Fatal(err)
	}
	if err := Channel(ctx, r.Env, e); err == nil {
		t.Fatal("partial projection acknowledged")
	}
	if err := flush(r.Ctx); err != nil || calls != 1 {
		t.Fatalf("flush %v, calls %d", err, calls)
	}
	for i, id := range []string{"a", "b"} {
		for _, cmd := range []bson.Raw{cmds[i+1], cmds[i+4]} {
			if cmd.Lookup("updates", "0", "q", "_id").StringValue() != digest(id+":follow") ||
				cmd.Lookup("updates", "0", "u", "$setOnInsert", "amount").AsInt64() != 1 {
				t.Fatalf("lost contribution fence %v", cmd)
			}
		}
	}
}

func TestTwitchGoalReplayDoesNotRepublish(t *testing.T) {
	r := wt.New(t)
	at := doc.ISOTime(r.Now())
	var state bson.M
	s := store{env: r.Env, live: scripted{
		find: func(bson.M) (any, error) {
			if state == nil {
				return nil, nil
			}
			return state, nil
		},
		insert: func(row any) error { state = row.(bson.M); return nil },
	}}
	calls := 0
	r.Cache(t, func(redis.Cmder) error {
		calls++
		return errors.New("lost acknowledgement")
	})
	ctx, flush := widgetfeed.WithPending(r.Ctx)
	o := observation{id: "g", kind: "follow", current: 1, target: 3, startedAt: at}
	for range 2 {
		if err := s.saveLive(ctx, "42", o, at, "receipt"); err != nil {
			t.Fatal(err)
		}
	}
	if err := flush(r.Ctx); err != nil || calls != 1 {
		t.Fatalf("flush %v, calls %d", err, calls)
	}
}
