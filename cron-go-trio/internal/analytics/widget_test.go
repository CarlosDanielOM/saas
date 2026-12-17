package analytics

import (
	"context"
	"errors"
	"testing"

	"dimacron/internal/activity"
	"dimacron/internal/domain"
	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestSubscriptionRefreshOrderAndReplay(t *testing.T) {
	r := wt.New(t)
	const ledger, sessions = activity.CollLedger, activity.CollSessions
	receipt := bson.M{"_id": bson.NewObjectID()}
	cmds := r.Script(t,
		wt.Find(ledger), wt.Find(ledger), wt.Find(ledger), wt.Insert(ledger), wt.Find(sessions, receipt),
		wt.Find(ledger, receipt), wt.Find(sessions, receipt),
		wt.Find(ledger, receipt), wt.Fail("find", ledger))
	calls := 0
	s := NewWith(r.Env, Deps{Publish: func(ctx context.Context, topic, message string) error {
		if ctx.Err() != nil || topic != "widget-feed" || message != `{"channel":"42","type":"session.refresh","data":{},"timestamp":1800000000000}` {
			t.Errorf("incorrect notification %s %s", topic, message)
		}
		if calls >= 3 {
			t.Error("unexpected extra refresh")
			return nil
		}
		at := []int{3, 5, 7}[calls]
		if cmds[at] == nil || cmds[at+1] != nil {
			t.Errorf("refresh out of order after command %d", at)
		}
		calls++
		return errors.New("unavailable")
	}})
	e := domain.Event{Type: "channel.subscription.received", Source: "twitch-eventsub", ChannelID: "42", EventKey: "sub",
		OccurredAt: r.Now(), Payload: bson.M{"event": bson.M{"user_id": "7"}}}
	// A receipt suppresses the increment on replay. The TS caller still
	// requests a single fresh snapshot after each successful ledger call.
	for range 2 {
		if err := s.ApplyStreamAnalyticsEvent(r.Ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	e.Type, e.EventKey = "channel.subscription.ended", "end"
	if err := s.ApplyStreamAnalyticsEvent(r.Ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyStreamAnalyticsEvent(r.Ctx, e); err == nil {
		t.Fatal("ledger failure was swallowed")
	}
	if calls != 3 {
		t.Fatalf("refreshes %d", calls)
	}
	logs := r.Log.Entries("error")
	if len(logs) != 4 || logs[0].Fields["function"] != "PubSubManager.publish" || logs[0].Fields["name"] != "widget-feed" {
		t.Fatalf("logs %v", logs)
	}
}
