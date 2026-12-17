package interactions

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestChannelLiveStateAndInteractionSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	clock := newFakeClock(now)
	store := newFakeStore()
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	channel := "canal-ñ😀"

	poll, err := ParseInteraction("channel.poll.progress", pollRaw(20, 10), "2026-12-17T09:59:00Z", "r-ñ")
	if err != nil {
		t.Fatalf("poll parse error: %v", err)
	}
	poll.Revision = 2
	store.setRow(channel+":poll", 2, encodeInteractionState(poll))
	pred, err := ParseInteraction("channel.prediction.progress", predictionRaw(3, 400), "2026-12-17T09:59:30Z", "p-ñ")
	if err != nil {
		t.Fatalf("prediction parse error: %v", err)
	}
	pred.Revision = 4
	store.setRow(channel+":prediction", 4, encodeInteractionState(pred))
	hype := ReduceHypeTrain(nil, mustHype(t, "channel.hype_train.begin", hypeBeginRaw(nil), liveTime(1000)), liveTime(1000), "h-ñ")
	store.setRow(channel+":hypetrain", 3, encodeStoredHypeTrain(hype))
	adRaw := map[string]any{"started_at": liveTime(0), "duration_seconds": "60", "is_automatic": "false"}
	ad, err := ParseAdBreak(adRaw)
	if err != nil {
		t.Fatalf("ad parse error: %v", err)
	}
	adStored := ReduceAdBreak(nil, ad, liveTime(0), "a-ñ")
	store.setRow(channel+":adbreak", 5, encodeStoredAdBreak(adStored))

	live, err := client.ChannelLiveState(context.Background(), channel)
	if err != nil {
		t.Fatalf("ChannelLiveState error: %v", err)
	}
	if live.Poll == nil || live.Poll.ID != poll.ID || live.Poll.Revision != 2 {
		t.Fatalf("live poll = %#v", live.Poll)
	}
	if live.Prediction == nil || live.Prediction.ID != pred.ID || live.Prediction.Revision != 4 {
		t.Fatalf("live prediction = %#v", live.Prediction)
	}
	if live.HypeTrain == nil || live.HypeTrain.Revision != 3 || live.HypeTrain.State == nil || live.HypeTrain.State.Train == nil {
		t.Fatalf("live hype = %#v", live.HypeTrain)
	}
	if live.AdBreak == nil || live.AdBreak.Revision != 5 || live.AdBreak.State == nil || live.AdBreak.State.Ad.Duration != 60 {
		t.Fatalf("live ad = %#v", live.AdBreak)
	}
	if live.ServerTime != now.UnixMilli() {
		t.Fatalf("serverTime = %d", live.ServerTime)
	}

	snapshot, err := client.InteractionSnapshot(context.Background(), channel)
	if err != nil {
		t.Fatalf("InteractionSnapshot error: %v", err)
	}
	if snapshot.Poll == nil || snapshot.Poll.ID != poll.ID || snapshot.Prediction == nil || snapshot.Prediction.ID != pred.ID {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if snapshot.ServerTime != now.UnixMilli() {
		t.Fatalf("snapshot serverTime = %d", snapshot.ServerTime)
	}

	empty, err := client.InteractionSnapshot(context.Background(), "other")
	if err != nil {
		t.Fatalf("empty snapshot error: %v", err)
	}
	if empty.Poll != nil || empty.Prediction != nil {
		t.Fatalf("empty snapshot = %#v", empty)
	}
	emptyLive, err := client.ChannelLiveState(context.Background(), "other")
	if err != nil {
		t.Fatalf("empty live error: %v", err)
	}
	if emptyLive.Poll != nil || emptyLive.Prediction != nil || emptyLive.HypeTrain != nil || emptyLive.AdBreak != nil {
		t.Fatalf("empty live = %#v", emptyLive)
	}

	want := errors.New("find unavailable")
	store.findErr = want
	if _, err := client.ChannelLiveState(context.Background(), channel); !errors.Is(err, want) {
		t.Fatalf("ChannelLiveState err = %v", err)
	}
	if _, err := client.InteractionSnapshot(context.Background(), channel); !errors.Is(err, want) {
		t.Fatalf("InteractionSnapshot err = %v", err)
	}
	if _, err := (&Client{}).ChannelLiveState(context.Background(), channel); err == nil {
		t.Fatalf("missing store must fail")
	}
	if _, err := (&Client{}).InteractionSnapshot(context.Background(), channel); err == nil {
		t.Fatalf("missing store must fail snapshot")
	}
}
