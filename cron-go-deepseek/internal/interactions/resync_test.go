package interactions

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

func TestResyncHypeTrainSuccessCoalescingAndClear(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC))
	store := newFakeStore()
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	channel := "canal-ñ😀"
	body := `{"data":[{"current":{
		"id":"train-1","type":"golden_kappa","total":"137","progress":"137","goal":"500","level":"1",
		"started_at":"` + liveTime(0) + `","expires_at":"` + liveTime(300000) + `",
		"top_contributions":[{"user_id":"1","user_login":"ame","user_name":"Áme😀","type":"bits","total":"100"}],
		"shared_train_participants":null,"is_shared_train":false
	},"all_time_high":{"level":"4","total":"900"}}]}`
	fake := &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		if call.auth.Kind != platform.TwitchAuthStreamer || call.auth.ChannelID != channel ||
			call.method != http.MethodGet || call.path != "hypetrain/status" ||
			call.query.Get("broadcaster_id") != channel {
			t.Fatalf("unexpected Helix call: %#v", call)
		}
		return platform.HelixResponse{Status: 200, Body: []byte(body)}, nil
	}}
	client.twitch = fake
	if err := client.ResyncHypeTrain(context.Background(), channel); err != nil {
		t.Fatalf("resync error: %v", err)
	}
	row := store.row(channel + ":hypetrain")
	if row == nil || row.revision != 1 {
		t.Fatalf("hype row = %#v", row)
	}
	decoded := decodeStoredHypeTrain(row.state)
	if decoded == nil || decoded.Train == nil || decoded.Train.ID != "train-1" || decoded.Train.Total != 137 ||
		decoded.Train.AllTimeHigh == nil || decoded.Train.AllTimeHigh.Level != 4 || decoded.Train.AllTimeHigh.Total != 900 {
		t.Fatalf("decoded hype = %#v", decoded)
	}
	if len(decoded.Receipts) != 1 || !strings.HasPrefix(decoded.Receipts[0], "helix:"+channel+":hypetrain:") {
		t.Fatalf("hype receipts = %#v", decoded.Receipts)
	}
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d", fake.callCount())
	}
	if err := client.ResyncHypeTrain(context.Background(), channel); err != nil {
		t.Fatalf("coalesced resync error: %v", err)
	}
	if fake.callCount() != 1 {
		t.Fatalf("coalesced call count = %d", fake.callCount())
	}
	clock.Advance(60 * time.Second)
	if err := client.ResyncHypeTrain(context.Background(), channel); err != nil {
		t.Fatalf("post-window resync error: %v", err)
	}
	if fake.callCount() != 2 || store.row(channel+":hypetrain").revision != 2 {
		t.Fatalf("post-window calls=%d row=%#v", fake.callCount(), store.row(channel+":hypetrain"))
	}

	// "none running" clears an active train and records the watermark.
	clearChannel := "clearing"
	active := ReduceHypeTrain(nil, mustHype(t, "channel.hype_train.begin", hypeBeginRaw(map[string]any{"id": "train-clear"}), liveTime(1000)), liveTime(1000), "seed")
	store.setRow(clearChannel+":hypetrain", 1, encodeStoredHypeTrain(active))
	clearFake := &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"current":null}]}`)}, nil
	}}
	client.twitch = clearFake
	if err := client.ResyncHypeTrain(context.Background(), clearChannel); err != nil {
		t.Fatalf("clear resync error: %v", err)
	}
	clearedRow := store.row(clearChannel + ":hypetrain")
	if clearedRow == nil || clearedRow.revision != 2 {
		t.Fatalf("cleared row = %#v", clearedRow)
	}
	cleared := decodeStoredHypeTrain(clearedRow.state)
	if cleared.Train != nil || cleared.Cleared == nil || cleared.Cleared.ID != "train-clear" {
		t.Fatalf("cleared state = %#v", cleared)
	}
}

func TestResyncHypeTrainProviderErrorsAndRevisionFence(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC))
	store := newFakeStore()
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	channel := "canal"

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 500}, nil
	}}
	if err := client.ResyncHypeTrain(context.Background(), channel); err == nil || err.Error() != "Hype train recovery failed: 500" {
		t.Fatalf("500 err = %v", err)
	}
	clock.Advance(2 * time.Minute)

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte("not-json")}, nil
	}}
	if err := client.ResyncHypeTrain(context.Background(), channel); err == nil {
		t.Fatalf("malformed JSON must fail")
	}
	clock.Advance(2 * time.Minute)

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"foo":1}]}`)}, nil
	}}
	if err := client.ResyncHypeTrain(context.Background(), channel); err == nil || err.Error() != "Hype train recovery: unexpected response" {
		t.Fatalf("unexpected response err = %v", err)
	}
	clock.Advance(2 * time.Minute)

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[]}`)}, nil
	}}
	if err := client.ResyncHypeTrain(context.Background(), channel); err == nil || err.Error() != "Hype train recovery: unexpected response" {
		t.Fatalf("empty response err = %v", err)
	}
	clock.Advance(2 * time.Minute)

	networkErr := errors.New("network down ñ")
	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, networkErr
	}}
	if err := client.ResyncHypeTrain(context.Background(), channel); !errors.Is(err, networkErr) {
		t.Fatalf("network err = %v", err)
	}
	clock.Advance(2 * time.Minute)

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitchclient.AuthError{Kind: "streamer", Message: "no token"}
	}}
	if err := client.ResyncHypeTrain(context.Background(), channel); err != nil {
		t.Fatalf("auth unavailable should be a silent no-op: %v", err)
	}
	if len(store.rows) != 0 {
		t.Fatalf("failed recovery wrote state: %#v", store.rows)
	}

	// A concurrent EventSub update between the revision read and save fences
	// the stale Helix answer.
	fenceChannel := "fenced"
	active := ReduceHypeTrain(nil, mustHype(t, "channel.hype_train.progress", hypeBeginRaw(map[string]any{"id": "train-fence", "total": int64(100)}), liveTime(1000)), liveTime(1000), "seed")
	store.setRow(fenceChannel+":hypetrain", 1, encodeStoredHypeTrain(active))
	fenceFake := &fakeTwitch{}
	fenceFake.handler = func(call fakeTwitchCall) (platform.HelixResponse, error) {
		store.bumpRevision(fenceChannel + ":hypetrain")
		body := `{"data":[{"current":{"id":"train-fence","type":"regular","total":"999","level":"2","started_at":"` + liveTime(0) + `","expires_at":"` + liveTime(300000) + `"}}]}`
		return platform.HelixResponse{Status: 200, Body: []byte(body)}, nil
	}
	client.twitch = fenceFake
	client.hype = nil
	if err := client.ResyncHypeTrain(context.Background(), fenceChannel); err != nil {
		t.Fatalf("fenced resync error: %v", err)
	}
	fencedRow := store.row(fenceChannel + ":hypetrain")
	if fencedRow.revision != 2 || decodeStoredHypeTrain(fencedRow.state).Train.Total != 100 {
		t.Fatalf("stale Helix answer overwrote newer state: %#v", fencedRow)
	}

	// Environment parsing mirrors Math.max(1000, Number(value) || 60000).
	if got := parseHypeResyncDuration(&platform.Env{Vars: platform.MapVars{"OVERLAY_HYPE_RESYNC_MS": "1500"}}); got != 1500*time.Millisecond {
		t.Fatalf("1500ms parsed as %v", got)
	}
	if got := parseHypeResyncDuration(&platform.Env{Vars: platform.MapVars{"OVERLAY_HYPE_RESYNC_MS": "nope"}}); got != 60*time.Second {
		t.Fatalf("invalid parsed as %v", got)
	}
	if got := parseHypeResyncDuration(&platform.Env{Vars: platform.MapVars{"OVERLAY_HYPE_RESYNC_MS": "0"}}); got != 60*time.Second {
		t.Fatalf("zero parsed as %v", got)
	}
	if got := parseHypeResyncDuration(&platform.Env{Vars: platform.MapVars{"OVERLAY_HYPE_RESYNC_MS": "-5"}}); got != time.Second {
		t.Fatalf("negative parsed as %v", got)
	}
}

func TestResyncInteractionsPollAndPrediction(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	store := newFakeStore()
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	channel := "canal-ñ😀"
	pollBody := `{"data":[{"id":"poll-ñ😀","title":"¿Elegir? 😀","status":"ACTIVE","started_at":"2026-12-17T09:59:00Z","ends_at":"2026-12-17T10:10:00Z","duration":"600",
		"choices":[{"id":"a","title":"Sí","votes":3,"channel_points_votes":1,"top_predictors":[{"user_id":"private"}]},{"id":"b","title":"No","votes":2}]}]}`
	predBody := `{"data":[{"id":"pred-1","title":"¿Ganará?","status":"LOCKED","started_at":"2026-12-17T09:59:00Z","prediction_window":120,"locks_at":null,
		"outcomes":[{"id":"a","title":"Sí","users":4,"channel_points":40,"color":"pink","top_predictors":[{"user_id":"private-user"}]},{"id":"b","title":"No","users":2,"channel_points":10}]}]}`
	var fake *fakeTwitch
	fake = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		if call.auth.Kind != platform.TwitchAuthStreamer || call.auth.ChannelID != channel || call.method != http.MethodGet {
			t.Fatalf("unexpected auth/method: %#v", call)
		}
		if call.query.Get("broadcaster_id") != channel || call.query.Get("first") != "1" {
			t.Fatalf("unexpected query: %#v", call.query)
		}
		switch call.path {
		case "polls":
			return platform.HelixResponse{Status: 200, Body: []byte(pollBody)}, nil
		case "predictions":
			return platform.HelixResponse{Status: 200, Body: []byte(predBody)}, nil
		default:
			t.Fatalf("unexpected endpoint: %s", call.path)
			return platform.HelixResponse{}, nil
		}
	}}
	client.twitch = fake
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); err != nil {
		t.Fatalf("poll resync error: %v", err)
	}
	pollRow := store.row(channel + ":poll")
	if pollRow == nil || pollRow.revision != 1 {
		t.Fatalf("poll row = %#v", pollRow)
	}
	pollState := decodeInteractionState(pollRow.state)
	if pollState == nil || pollState.ID != "poll-ñ😀" || pollState.Phase != InteractionPhaseActive ||
		pollState.Choices[0].Votes != 3 || *pollState.Choices[0].ChannelPointsVotes != 1 {
		t.Fatalf("poll state = %#v", pollState)
	}
	if !strings.HasPrefix(pollState.Receipt, "helix:"+channel+":poll:") {
		t.Fatalf("poll receipt = %q", pollState.Receipt)
	}
	if strings.Contains(encodedJSON(pollRow.state), "private") {
		t.Fatalf("poll recovery leaked private data")
	}
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d", fake.callCount())
	}
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); err != nil {
		t.Fatalf("coalesced poll resync error: %v", err)
	}
	if fake.callCount() != 1 {
		t.Fatalf("poll coalescing calls = %d", fake.callCount())
	}
	clock.Advance(61 * time.Second)
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); err != nil {
		t.Fatalf("post-window poll resync error: %v", err)
	}
	if fake.callCount() != 2 || store.row(channel+":poll").revision != 2 {
		t.Fatalf("post-window poll calls=%d row=%#v", fake.callCount(), store.row(channel+":poll"))
	}

	if err := client.ResyncInteractions(context.Background(), channel, []string{"prediction"}); err != nil {
		t.Fatalf("prediction resync error: %v", err)
	}
	predRow := store.row(channel + ":prediction")
	if predRow == nil || predRow.revision != 1 {
		t.Fatalf("prediction row = %#v", predRow)
	}
	predState := decodeInteractionState(predRow.state)
	if predState == nil || predState.Kind != InteractionKindPrediction || predState.Phase != InteractionPhaseLocked || predState.Deadline != nil {
		t.Fatalf("prediction state = %#v", predState)
	}
	if predState.OccurredAt != wire.FormatISO(time.UnixMilli(clock.Now().UnixMilli())) {
		t.Fatalf("prediction occurredAt = %q", predState.OccurredAt)
	}
	if strings.Contains(encodedJSON(predRow.state), "private") {
		t.Fatalf("prediction recovery leaked private predictors")
	}
}

func TestResyncInteractionsErrorsInvalidPhaseAndEnd(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	store := newFakeStore()
	client := newTestClient(store, &fakeGoalApplier{}, clock)
	channel := "canal"

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 502}, nil
	}}
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); err == nil || err.Error() != "Interaction recovery failed: 502" {
		t.Fatalf("502 err = %v", err)
	}
	clock.Advance(61 * time.Second)

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"p","status":"WEIRD"}]}`)}, nil
	}}
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); err != nil {
		t.Fatalf("unknown phase should be ignored: %v", err)
	}
	if len(store.rows) != 0 {
		t.Fatalf("unknown phase wrote state")
	}
	clock.Advance(61 * time.Second)

	providerErr := errors.New("twitch unavailable ñ😀")
	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, providerErr
	}}
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); !errors.Is(err, providerErr) {
		t.Fatalf("provider err = %v", err)
	}
	clock.Advance(61 * time.Second)

	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitchclient.AuthError{Kind: "streamer", Message: "no token"}
	}}
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); err != nil {
		t.Fatalf("auth unavailable should be silent: %v", err)
	}
	clock.Advance(61 * time.Second)

	store.loadErr = errors.New("store unavailable")
	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"p","title":"t","status":"ACTIVE","started_at":"2026-12-17T09:59:00Z","ends_at":"2026-12-17T10:10:00Z","choices":[{"id":"a","title":"A","votes":1},{"id":"b","title":"B","votes":2}]}]}`)}, nil
	}}
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); !errors.Is(err, store.loadErr) {
		t.Fatalf("store err = %v", err)
	}
	store.loadErr = nil
	clock.Advance(61 * time.Second)

	// Completed poll maps to channel.poll.end and persists terminal state.
	client.twitch = &fakeTwitch{handler: func(call fakeTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"p-end","title":"t","status":"COMPLETED","started_at":"2026-12-17T09:59:00Z","ended_at":"2026-12-17T10:05:00Z","choices":[{"id":"a","title":"A","votes":3},{"id":"b","title":"B","votes":2}]}]}`)}, nil
	}}
	if err := client.ResyncInteractions(context.Background(), channel, []string{"poll"}); err != nil {
		t.Fatalf("completed poll resync error: %v", err)
	}
	endedRow := store.row(channel + ":poll")
	ended := decodeInteractionState(endedRow.state)
	if ended == nil || ended.Phase != InteractionPhaseCompleted || ended.EndedAt == nil || *ended.EndedAt != "2026-12-17T10:05:00Z" {
		t.Fatalf("completed poll state = %#v", ended)
	}
}
