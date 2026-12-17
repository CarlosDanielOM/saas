package functions

import (
	"context"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func twitchTestPollSnapshot(votes []int64, status string) *twitchInteractionSnapshot {
	titles := []string{"Nuke", "Mirage", "Taco Bell ñ😀"}
	options := make([]twitchInteractionOption, 0, len(votes))
	for index, vote := range votes {
		if index >= len(titles) {
			titles = append(titles, "Option")
		}
		options = append(options, twitchInteractionOption{ID: "c" + ValueString(index), Title: titles[index], Value: vote, Users: 0})
	}
	return &twitchInteractionSnapshot{
		Kind:    "poll",
		ID:      "p1",
		Title:   "¿Mejor mapa? ñ😀",
		Status:  status,
		Options: options,
		At:      1000,
	}
}

func twitchTestPredictionSnapshot(status string, winnerID *string) *twitchInteractionSnapshot {
	return &twitchInteractionSnapshot{
		Kind:   "prediction",
		ID:     "x1",
		Title:  "¿Ganamos? ñ",
		Status: status,
		Options: []twitchInteractionOption{
			{ID: "o1", Title: "Sí", Value: 6400, Users: 18},
			{ID: "o2", Title: "No", Value: 3600, Users: 7},
		},
		WinnerID: winnerID,
		At:       1000,
	}
}

func TestInteractionPureReadsAndUTF8(t *testing.T) {
	poll := twitchInteractionPollReads()
	prediction := twitchInteractionPredictionReads()
	snapshot := twitchTestPollSnapshot([]int64{5, 5, 2}, "active")
	if got := poll["options"](snapshot, ""); got != `["Nuke","Mirage","Taco Bell ñ😀"]` {
		t.Fatalf("options = %q", got)
	}
	if got := poll["values"](snapshot, ""); got != `[5,5,2]` {
		t.Fatalf("values = %q", got)
	}
	if got := poll["total"](snapshot, ""); got != "12" {
		t.Fatalf("total = %q", got)
	}
	if got := poll["title"](snapshot, ""); got != "¿Mejor mapa? ñ😀" {
		t.Fatalf("title = %q", got)
	}
	if got := poll["status"](snapshot, ""); got != "active" {
		t.Fatalf("status = %q", got)
	}
	if got := poll["votes"](snapshot, "taco bell ñ😀"); got != "2" {
		t.Fatalf("votes title = %q", got)
	}
	if got := poll["votes"](snapshot, "2"); got != "5" {
		t.Fatalf("votes number = %q", got)
	}
	if got := poll["votes"](snapshot, "Dust"); got != "" || poll["votes"](snapshot, "") != "" {
		t.Fatalf("missing votes = %q", got)
	}

	ended := twitchTestPollSnapshot([]int64{1, 7, 2}, "ended")
	if poll["result"](ended, "") != "Mirage" || poll["tied"](ended, "") != "" {
		t.Fatalf("leader = %q tied=%q", poll["result"](ended, ""), poll["tied"](ended, ""))
	}
	tied := twitchTestPollSnapshot([]int64{5, 5, 2}, "ended")
	if poll["result"](tied, "") != "" || poll["tied"](tied, "") != `["Nuke","Mirage"]` {
		t.Fatalf("tie = %q tied=%q", poll["result"](tied, ""), poll["tied"](tied, ""))
	}
	zero := twitchTestPollSnapshot([]int64{0, 0, 0}, "ended")
	if poll["result"](zero, "") != "" || poll["tied"](zero, "") != `["Nuke","Mirage","Taco Bell ñ😀"]` {
		t.Fatalf("zero votes = %q %q", poll["result"](zero, ""), poll["tied"](zero, ""))
	}
	canceled := twitchTestPollSnapshot([]int64{1, 7, 2}, "canceled")
	if poll["result"](canceled, "") != "" || poll["tied"](canceled, "") != "" || poll["values"](canceled, "") != `[1,7,2]` {
		t.Fatalf("canceled = %q %q %q", poll["result"](canceled, ""), poll["tied"](canceled, ""), poll["values"](canceled, ""))
	}
	none := &twitchInteractionSnapshot{Kind: "poll", Status: "none", Options: []twitchInteractionOption{}, At: 1000}
	for _, name := range []string{"title", "options", "values", "result", "tied"} {
		if got := poll[name](none, ""); got != "" {
			t.Fatalf("none %s = %q", name, got)
		}
	}
	if poll["total"](none, "") != "0" || poll["status"](none, "") != "none" {
		t.Fatalf("none total/status = %q/%q", poll["total"](none, ""), poll["status"](none, ""))
	}

	running := twitchTestPredictionSnapshot("locked", nil)
	if prediction["options"](running, "") != `["Sí","No"]` ||
		prediction["values"](running, "") != `[6400,3600]` ||
		prediction["total"](running, "") != "10000" ||
		prediction["points"](running, "no") != "3600" ||
		prediction["users"](running, "1") != "18" ||
		prediction["users"](running, "") != "" ||
		prediction["status"](running, "") != "locked" ||
		prediction["result"](running, "") != "" {
		t.Fatalf("prediction running reads failed")
	}
	winner := "o2"
	if got := prediction["result"](twitchTestPredictionSnapshot("ended", &winner), ""); got != "No" {
		t.Fatalf("prediction winner = %q", got)
	}
	if got := prediction["result"](twitchTestPredictionSnapshot("canceled", &winner), ""); got != "" {
		t.Fatalf("prediction canceled result = %q", got)
	}
	// HTML and Unicode survive option lists unescaped.
	htmlSnapshot := &twitchInteractionSnapshot{
		Kind: "poll", Status: "active",
		Options: []twitchInteractionOption{
			{ID: "a", Title: "A&B <C> ñ😀", Value: 1},
			{ID: "b", Title: "D&E >F>", Value: 1},
		},
	}
	if got := poll["tied"](htmlSnapshot, ""); !strings.Contains(got, "A&B <C> ñ😀") || !strings.Contains(got, "D&E >F>") {
		t.Fatalf("tied HTML escaping = %q", got)
	}
}

func TestInteractionEventSnapshotsAndValidation(t *testing.T) {
	now := float64(time.Date(2026, 11, 17, 20, 0, 0, 0, time.UTC).UnixMilli())
	event := map[string]any{
		"id":                  "ended-poll",
		"broadcaster_user_id": "1",
		"title":               "¿Cena? ñ😀",
		"started_at":          "2026-11-17T19:59:00Z",
		"ended_at":            "2026-11-17T20:00:00Z",
		"status":              "completed",
		"choices": []any{
			map[string]any{"id": "a", "title": "Pizza", "votes": float64(4), "channel_points_votes": float64(0)},
			map[string]any{"id": "b", "title": "Tacos al pastor", "votes": float64(4), "channel_points_votes": float64(1)},
			map[string]any{"id": "c", "title": "Sushi", "votes": float64(1), "channel_points_votes": float64(0)},
		},
	}
	snapshot := twitchEventSnapshot("channel.poll.end", event, now)
	if snapshot == nil || snapshot.Status != "ended" || snapshot.Title != "¿Cena? ñ😀" || len(snapshot.Options) != 3 {
		t.Fatalf("event snapshot = %+v", snapshot)
	}
	if snapshot.Options[1].Value != 4 || snapshot.Options[1].Users != 0 {
		t.Fatalf("option mapping = %+v", snapshot.Options[1])
	}

	badStatus := map[string]any{}
	for key, value := range event {
		badStatus[key] = value
	}
	badStatus["status"] = "active"
	if twitchEventSnapshot("channel.poll.end", badStatus, now) != nil {
		t.Fatal("invalid ended status accepted")
	}
	duplicate := map[string]any{}
	for key, value := range event {
		duplicate[key] = value
	}
	duplicate["choices"] = []any{
		map[string]any{"id": "a", "title": "Pizza", "votes": float64(1)},
		map[string]any{"id": "a", "title": "Other", "votes": float64(1)},
	}
	if twitchEventSnapshot("channel.poll.end", duplicate, now) != nil {
		t.Fatal("duplicate ids accepted")
	}
	excess := map[string]any{}
	for key, value := range event {
		excess[key] = value
	}
	excess["choices"] = []any{
		map[string]any{"id": "a", "title": "Pizza", "votes": float64(1), "channel_points_votes": float64(2)},
		map[string]any{"id": "b", "title": "Other", "votes": float64(1)},
	}
	if twitchEventSnapshot("channel.poll.end", excess, now) != nil {
		t.Fatal("channel points votes over total accepted")
	}
	begin := map[string]any{
		"id": "poll-b", "title": "Begin", "started_at": "2026-11-17T19:59:00Z",
		"ends_at": "2026-11-17T20:04:00Z",
		"choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": float64(0)},
			map[string]any{"id": "b", "title": "B", "votes": float64(0)},
		},
	}
	active := twitchEventSnapshot("channel.poll.begin", begin, now)
	if active == nil || active.Status != "active" || active.EndsAt == nil || *active.EndsAt != now+240000 {
		t.Fatalf("active snapshot = %+v", active)
	}

	// Referenced command payload without an EventSub type.
	payload := twitchPayloadSnapshot("poll", event, now)
	if payload == nil || payload.ID != "ended-poll" || payload.WinnerID != nil {
		t.Fatalf("payload snapshot = %+v", payload)
	}
	predEvent := map[string]any{
		"id": "p", "title": "¿Ganamos?", "started_at": "2026-11-17T19:59:00Z", "status": "resolved",
		"ended_at": "2026-11-17T20:00:00Z", "winning_outcome_id": "o1",
		"outcomes": []any{
			map[string]any{"id": "o1", "title": "Sí", "users": float64(3), "channel_points": float64(900)},
			map[string]any{"id": "o2", "title": "No", "users": float64(1), "channel_points": float64(100)},
		},
	}
	pred := twitchEventSnapshot("channel.prediction.end", predEvent, now)
	if pred == nil || pred.Status != "ended" || pred.WinnerID == nil || *pred.WinnerID != "o1" ||
		len(pred.Options) != 2 || pred.Options[0].Value != 900 || pred.Options[0].Users != 3 {
		t.Fatalf("prediction event snapshot = %+v", pred)
	}
	lockedEvent := map[string]any{
		"id": "p", "title": "¿Ganamos?", "started_at": "2026-11-17T19:59:00Z",
		"locked_at": "2026-11-17T20:00:00Z",
		"outcomes": []any{
			map[string]any{"id": "o1", "title": "Sí", "users": float64(3), "channel_points": float64(900)},
			map[string]any{"id": "o2", "title": "No", "users": float64(1), "channel_points": float64(100)},
		},
	}
	locked := twitchEventSnapshot("channel.prediction.lock", lockedEvent, now)
	if locked == nil || locked.Status != "locked" {
		t.Fatalf("locked snapshot = %+v", locked)
	}
}

func twitchTestRunInteraction(t *testing.T, kind string, read twitchInteractionRead, ctx context.Context, call *ast.Call, args []ast.Value) string {
	t.Helper()
	value, err := twitchInteractionHandler(kind, read)(ctx, call, args)
	if err != nil {
		t.Fatal(err)
	}
	return ValueString(value)
}

func TestInteractionHandlersMemoizePerRunAndUseEventData(t *testing.T) {
	ctx := context.Background()
	event := map[string]any{
		"id": "ended-poll", "broadcaster_user_id": "1", "title": "¿Cena? ñ", "status": "completed",
		"started_at": "2026-11-17T19:59:00Z", "ended_at": "2026-11-17T20:00:00Z",
		"choices": []any{
			map[string]any{"id": "a", "title": "Pizza", "votes": float64(4)},
			map[string]any{"id": "b", "title": "Tacos", "votes": float64(4)},
			map[string]any{"id": "c", "title": "Sushi", "votes": float64(1)},
		},
	}
	astCtx := twitchTestContext("1")
	astCtx.EventData = event
	astCtx.EventsubData = map[string]any{"type": "channel.poll.end"}
	call := &ast.Call{Env: &platform.Env{}, Context: astCtx}
	run := func(name string) string {
		reads := twitchInteractionPollReads()
		value, err := twitchInteractionHandler("poll", reads[name])(ctx, call, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ValueString(value)
	}
	if got := run("title"); got != "¿Cena? ñ" {
		t.Fatalf("title = %q", got)
	}
	if got := run("status"); got != "ended" {
		t.Fatalf("status = %q", got)
	}
	if got := run("total"); got != "9" {
		t.Fatalf("total = %q", got)
	}
	if got := run("result"); got != "" {
		t.Fatalf("result = %q", got)
	}
	if got := run("tied"); got != `["Pizza","Tacos"]` {
		t.Fatalf("tied = %q", got)
	}
	// The first snapshot is remembered for the whole run.
	astCtx.EventData = map[string]any{
		"id": "ended-poll", "title": "Mutated", "status": "completed",
		"started_at": "2026-11-17T19:59:00Z", "ended_at": "2026-11-17T20:00:00Z",
		"choices": []any{
			map[string]any{"id": "a", "title": "Pizza", "votes": float64(9)},
			map[string]any{"id": "b", "title": "Tacos", "votes": float64(1)},
		},
	}
	if got := run("result"); got != "" || run("tied") != `["Pizza","Tacos"]` {
		t.Fatalf("memoized run changed = %q / %q", run("result"), run("tied"))
	}
	nextCtx := twitchTestContext("1")
	nextCtx.EventData = map[string]any{
		"id": "ended-poll", "title": "Next", "status": "completed",
		"started_at": "2026-11-17T19:59:00Z", "ended_at": "2026-11-17T20:00:00Z",
		"choices": []any{
			map[string]any{"id": "a", "title": "Pizza", "votes": float64(9)},
			map[string]any{"id": "b", "title": "Tacos", "votes": float64(1)},
		},
	}
	nextCtx.EventsubData = map[string]any{"type": "channel.poll.end"}
	nextCall := &ast.Call{Env: &platform.Env{}, Context: nextCtx}
	if got := twitchTestRunInteraction(t, "poll", twitchInteractionPollReads()["result"], ctx, nextCall, nil); got != "Pizza" {
		t.Fatalf("new run result = %q", got)
	}
	// Referenced command payload only (no EventSub type).
	referenced := twitchTestContext("1")
	referenced.EventData = map[string]any{
		"id": "ended-poll", "title": "Ref", "status": "completed",
		"started_at": "2026-11-17T19:59:00Z", "ended_at": "2026-11-17T20:00:00Z",
		"choices": []any{
			map[string]any{"id": "a", "title": "Pizza", "votes": float64(4)},
			map[string]any{"id": "b", "title": "Tacos", "votes": float64(4)},
		},
		"chatter_user_id": "9", "chatter_user_login": "viewer",
	}
	referenced.EventsubData = map[string]any{}
	refCall := &ast.Call{Env: &platform.Env{}, Context: referenced}
	if got := twitchTestRunInteraction(t, "poll", twitchInteractionPollReads()["tied"], ctx, refCall, nil); got != `["Pizza","Tacos"]` {
		t.Fatalf("referenced tied = %q", got)
	}
	// A different EventSub type does not seed from its payload; with no channel it is unavailable.
	follow := twitchTestContext("")
	follow.EventData = event
	follow.EventsubData = map[string]any{"type": "channel.follow"}
	followCall := &ast.Call{Env: &platform.Env{}, Context: follow}
	if got := twitchTestRunInteraction(t, "poll", twitchInteractionPollReads()["status"], ctx, followCall, nil); got != "unavailable" {
		t.Fatalf("follow status = %q", got)
	}
	// Prediction event data answers without Twitch.
	astCtx2 := twitchTestContext("1")
	astCtx2.EventData = map[string]any{
		"id": "p", "title": "¿Ganamos?", "status": "resolved",
		"started_at": "2026-11-17T19:59:00Z", "ended_at": "2026-11-17T20:00:00Z", "winning_outcome_id": "o1",
		"outcomes": []any{
			map[string]any{"id": "o1", "title": "Sí", "users": float64(3), "channel_points": float64(900)},
			map[string]any{"id": "o2", "title": "No", "users": float64(1), "channel_points": float64(100)},
		},
	}
	astCtx2.EventsubData = map[string]any{"type": "channel.prediction.end"}
	predCall := &ast.Call{Env: &platform.Env{}, Context: astCtx2}
	predReads := twitchInteractionPredictionReads()
	if got := twitchTestRunInteraction(t, "prediction", predReads["result"], ctx, predCall, []ast.Value{}); got != "Sí" {
		t.Fatalf("prediction result = %q", got)
	}
	if got := twitchTestRunInteraction(t, "prediction", predReads["points"], ctx, predCall, []ast.Value{"Sí"}); got != "900" {
		t.Fatalf("prediction points by title = %q", got)
	}
	if got := twitchTestRunInteraction(t, "prediction", predReads["users"], ctx, predCall, []ast.Value{"2"}); got != "1" {
		t.Fatalf("prediction users by number = %q", got)
	}
}

func TestInteractionReadCacheTTLCanceledAndProviderError(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 17, 20, 0, 0, 0, time.UTC)
	clock := newTwitchTestClock(now)
	redisClient := newTwitchTestRedis()
	twitch := &twitchTestTwitch{}
	pollResponse := func(status string) string {
		return `{"data":[{"id":"poll1","title":"¿Mapa? ñ","status":"` + status + `","broadcaster_id":"ch","broadcaster_login":"canal","started_at":"2026-11-17T19:59:00Z","duration":300,"choices":[{"id":"a","title":"A","votes":5,"channel_points_votes":0},{"id":"b","title":"B","votes":3,"channel_points_votes":0}]}]}`
	}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path != "polls" || call.Method != "GET" {
			t.Fatalf("unexpected call %+v", call)
		}
		return twitchTestResponse(200, pollResponse("ACTIVE")), nil
	}
	env := &platform.Env{Twitch: twitch, Cache: &twitchTestCacheProvider{client: redisClient}, Clock: clock}
	first := twitchReadInteraction(ctx, env, "ch", "poll")
	if first.Status != "active" || first.ID != "poll1" || len(first.Options) != 2 || first.Options[0].Value != 5 {
		t.Fatalf("first read = %+v", first)
	}
	if len(twitch.recorded()) != 1 {
		t.Fatalf("Twitch calls = %d", len(twitch.recorded()))
	}
	if ttl := redisClient.ttls["twitch:ch:poll:snapshot"]; ttl != 5*time.Second {
		t.Fatalf("unfed ttl = %v", ttl)
	}
	second := twitchReadInteraction(ctx, env, "ch", "poll")
	if len(twitch.recorded()) != 1 || second.ID != "poll1" {
		t.Fatalf("cached read calls=%d snapshot=%+v", len(twitch.recorded()), second)
	}
	clock.advance(6 * time.Second)
	_ = twitchReadInteraction(ctx, env, "ch", "poll")
	if len(twitch.recorded()) != 2 {
		t.Fatalf("after expiry Twitch calls = %d", len(twitch.recorded()))
	}

	// A fed channel stores the snapshot for an hour.
	redisClient2 := newTwitchTestRedis()
	redisClient2.data["twitch:ch:poll:feed"] = "1"
	env2 := &platform.Env{Twitch: twitch, Cache: &twitchTestCacheProvider{client: redisClient2}, Clock: clock}
	twitch.calls = nil
	_ = twitchReadInteraction(ctx, env2, "ch", "poll")
	if ttl := redisClient2.ttls["twitch:ch:poll:snapshot"]; ttl != 3600*time.Second {
		t.Fatalf("fed ttl = %v", ttl)
	}

	// Canceled marker turns a finished poll into canceled.
	redisClient.data["twitch:ch:poll:canceled:poll1"] = "1"
	twitch.calls = nil
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, pollResponse("COMPLETED")), nil
	}
	redisClient.hashes = make(map[string]map[string]string)
	clock.advance(10 * time.Second)
	canceled := twitchReadInteraction(ctx, env, "ch", "poll")
	if canceled.Status != "canceled" {
		t.Fatalf("canceled snapshot = %+v", canceled)
	}
	delete(redisClient.data, "twitch:ch:poll:canceled:poll1")

	// Provider error becomes unavailable (or none for a not_found type) and stays empty.
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(503, `{"error":"Unavailable","message":"Twitch unavailable","status":503}`), nil
	}
	redisClient.hashes = make(map[string]map[string]string)
	redisClient.data = map[string]string{}
	clock.advance(10 * time.Second)
	failed := twitchReadInteraction(ctx, env, "ch", "poll")
	if failed.Status != "unavailable" || len(failed.Options) != 0 {
		t.Fatalf("failed snapshot = %+v", failed)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(404, `{"error":"Not Found","message":"Missing","status":404}`), nil
	}
	redisClient.hashes = make(map[string]map[string]string)
	redisClient.data = map[string]string{}
	clock.advance(10 * time.Second)
	none := twitchReadInteraction(ctx, env, "ch", "poll")
	if none.Status != "none" {
		t.Fatalf("not found snapshot = %+v", none)
	}

	// mark/unmark canceled marker helpers.
	redisClient.data = make(map[string]string)
	twitchMarkPollCanceled(ctx, env, "ch", "poll1")
	if redisClient.data["twitch:ch:poll:canceled:poll1"] != "1" {
		t.Fatalf("mark canceled = %#v", redisClient.data)
	}
	twitchUnmarkPollCanceled(ctx, env, "ch", "poll1")
	if _, exists := redisClient.data["twitch:ch:poll:canceled:poll1"]; exists {
		t.Fatalf("unmark left marker = %#v", redisClient.data)
	}
	if _, exists := redisClient.hashes["twitch:ch:poll:snapshot"]; !exists {
		t.Fatalf("unmark did not invalidate snapshot: %#v", redisClient.hashes)
	}
}
