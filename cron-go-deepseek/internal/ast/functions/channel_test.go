package functions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func twitchTestCategory(name, id string) string {
	return `{"id":"` + id + `","name":"` + name + `","box_art_url":""}`
}

func twitchTestCategoryData(names ...string) string {
	items := make([]string, 0, len(names))
	for index, name := range names {
		items = append(items, twitchTestCategory(name, "id-"+name+"-"+string(rune('a'+index))))
	}
	return `{"data":[` + strings.Join(items, ",") + `]}`
}

func TestCategoryTokenizationAndMatchScoreUTF8(t *testing.T) {
	cases := []struct {
		query string
		title string
		want  int64
	}{
		{"baldurs gate3", "Baldur’s Gate III", 3},
		{"  Pokémon:   Violet  ", "Pokémon Violet", 3},
		{"mortal shell 2", "Mortal Shell II", 3},
		{"mortal shell 2", "Mortal Shell", 0},
		{"final fantasy 14 online", "FINAL FANTASY XIV Online", 3},
		{"dark souls 3", "Dark Souls III: The Fire Fades Edition", 1},
		{"fort", "Fortnite", 2},
		{"fort", "Fortnite Festival", 1},
		{"V Rising", "V Rising", 4},
		{"witcher 3", "The Witcher 3: Wild Hunt", 1},
		{"cyberpunk 2077", "Cyberpunk 2077", 4},
		{"", "Anything", 0},
	}
	for _, tc := range cases {
		if got := twitchCategoryMatchScore(tc.query, tc.title); got != tc.want {
			t.Fatalf("score(%q,%q) = %d, want %d", tc.query, tc.title, got, tc.want)
		}
	}
	got := twitchCategoryQueries("mortal shell 2")
	if strings.Join(got, "|") != "mortal shell 2|mortal shell ii|mortal shell" {
		t.Fatalf("queries = %v", got)
	}
	got = twitchCategoryQueries("dark souls III")
	if strings.Join(got, "|") != "dark souls iii|dark souls 3|dark souls" {
		t.Fatalf("queries uppercase roman = %v", got)
	}
}

func TestSearchCategoriesRomanQueriesAmbiguityAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	var queries []string
	var payloads map[string]string
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		query := call.Query.Get("query")
		queries = append(queries, query)
		if payloads != nil {
			if body, ok := payloads[query]; ok {
				return twitchTestResponse(200, body), nil
			}
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
		return twitchTestResponse(200, `{"data":[{"id":"same","name":"Mortal Shell II"}]}`), nil
	}
	env := twitchTestEnv(twitch, nil)
	payloads = map[string]string{
		"mortal shell 2":  twitchTestCategoryData("Mortal Shell"),
		"mortal shell ii": twitchTestCategoryData("Mortal Shell II"),
	}
	result := twitchSearchCategories(ctx, env, "mortal shell 2")
	if result.Err || len(result.Items) != 1 || twitchStringField(result.Items[0], "name") != "Mortal Shell II" {
		t.Fatalf("search result = %+v", result)
	}
	if strings.Join(queries, "|") != "mortal shell 2|mortal shell ii" {
		t.Fatalf("queries = %v", queries)
	}
	if call := twitch.recorded()[0]; call.Query.Get("first") != "100" {
		t.Fatalf("first = %q", call.Query.Get("first"))
	}

	queries = nil
	payloads = map[string]string{
		"mortal shell 2":  twitchTestCategoryData("Mortal Shell"),
		"mortal shell ii": twitchTestCategoryData("Mortal Shell II"),
	}
	if result := twitchSearchCategories(ctx, env, "mortal shell 2"); result.Err || twitchStringField(result.Items[0], "name") != "Mortal Shell II" {
		t.Fatalf("second search result = %+v", result)
	}

	queries = nil
	payloads = map[string]string{
		"dark souls 3":   `{"data":[]}`,
		"dark souls iii": `{"data":[]}`,
		"dark souls":     twitchTestCategoryData("Dark Souls", "Dark Souls II", "Dark Souls III: The Fire Fades Edition"),
	}
	result = twitchSearchCategories(ctx, env, "dark souls 3")
	if result.Err || len(result.Items) != 1 || twitchStringField(result.Items[0], "name") != "Dark Souls III: The Fire Fades Edition" {
		t.Fatalf("base search result = %+v", result)
	}
	if strings.Join(queries, "|") != "dark souls 3|dark souls iii|dark souls" {
		t.Fatalf("base queries = %v", queries)
	}

	queries = nil
	payloads = map[string]string{
		"final fantasy 8":    twitchTestCategoryData("Final Fantasy VII", "Final Fantasy XIV", "Final Fantasy XVI"),
		"final fantasy viii": twitchTestCategoryData("Final Fantasy VII", "Final Fantasy XIV", "Final Fantasy XVI"),
		"final fantasy":      twitchTestCategoryData("Final Fantasy VII", "Final Fantasy XIV", "Final Fantasy XVI"),
	}
	result = twitchSearchCategories(ctx, env, "final fantasy 8")
	// Different installments do not match the requested number, leaving no ranked results.
	if result.Err || len(result.Items) != 0 {
		t.Fatalf("roman numeral mismatch result = %+v", result)
	}
	payloads = map[string]string{
		"final fantasy": twitchTestCategoryData("Final Fantasy VII", "Final Fantasy XIV", "Final Fantasy XVI"),
	}
	result = twitchSearchCategories(ctx, env, "final fantasy")
	if !result.Err || result.Status != 409 || !strings.Contains(result.Message, "Final Fantasy VII; Final Fantasy XIV") {
		t.Fatalf("ambiguous result = %+v", result)
	}

	payloads = nil
	queries = nil
	result = twitchSearchCategories(ctx, env, "   ")
	if !result.Err || result.Message != "Please provide a game name" || len(queries) != 0 {
		t.Fatalf("empty query result = %+v queries=%v", result, queries)
	}

	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(401, `{"error":"Unauthorized","message":"Fixture denied","status":401}`), nil
	}
	result = twitchSearchCategories(ctx, env, "mortal shell 2")
	if !result.Err || result.Message != "Fixture denied" || result.Status != 401 || result.Type != "Unauthorized" {
		t.Fatalf("provider error = %+v", result)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(503, `{"message":"Fixture unavailable"}`), nil
	}
	result = twitchSearchCategories(ctx, env, "mortal shell 2")
	if !result.Err || result.Message != "Fixture unavailable" || result.Status != 503 || result.Type != "error" {
		t.Fatalf("HTTP error = %+v", result)
	}
}

func TestSetGameTitleRaidAndUnraidActions(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		switch {
		case call.Method == http.MethodGet && call.Path == "search/categories":
			return twitchTestResponse(200, `{"data":[{"id":"509658","name":"Just Chatting"}]}`), nil
		case call.Method == http.MethodPatch && call.Path == "channels":
			return twitchTestResponse(204, ""), nil
		case call.Method == http.MethodPost && call.Path == "chat/messages":
			return twitchTestResponse(200, `{"data":[{"is_sent":true}]}`), nil
		case call.Method == http.MethodGet && call.Path == "users":
			if call.Query.Get("login") == "friendly" {
				return twitchTestResponse(200, `{"data":[{"id":"999","login":"friendly"}]}`), nil
			}
			return twitchTestResponse(200, `{"data":[]}`), nil
		case call.Method == http.MethodPost && call.Path == "raids":
			return twitchTestResponse(200, `{"data":[]}`), nil
		case call.Method == http.MethodDelete && call.Path == "raids":
			return twitchTestResponse(204, ""), nil
		default:
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
	}
	env := twitchTestEnv(twitch, nil)
	call := &ast.Call{Env: env, Context: twitchTestContext("ch-ñ")}
	if got, _ := twitchSetGameHandler(ctx, call, nil); got != "Usage: $(set.game game name)" {
		t.Fatalf("empty set.game = %#v", got)
	}
	if got, _ := twitchSetGameHandler(ctx, call, []ast.Value{"Just Chatting"}); got != "" {
		t.Fatalf("set.game = %#v", got)
	}
	recorded := twitch.recorded()
	if len(recorded) != 3 || recorded[0].Path != "search/categories" || recorded[1].Path != "channels" ||
		recorded[1].Method != http.MethodPatch || recorded[1].Auth.Kind != platform.TwitchAuthStreamer || recorded[1].Auth.ChannelID != "ch-ñ" {
		t.Fatalf("set.game calls = %+v", recorded)
	}
	if body := recorded[1].Body.(map[string]any); body["game_id"] != "509658" {
		t.Fatalf("set.game body = %#v", body)
	}
	chatBody := recorded[2].Body.(map[string]any)
	if chatBody["message"] != "Game updated to: Just Chatting" || chatBody["sender_id"] != twitchBotAccountID || chatBody["for_source_only"] != true {
		t.Fatalf("chat body = %#v", chatBody)
	}

	twitch.calls = nil
	if got, _ := twitchSetTitleHandler(ctx, call, []ast.Value{"Título ñ😀"}); got != "" {
		t.Fatalf("set.title = %#v", got)
	}
	recorded = twitch.recorded()
	if len(recorded) != 2 || recorded[0].Path != "channels" || recorded[0].Body.(map[string]any)["title"] != "Título ñ😀" {
		t.Fatalf("set.title calls = %+v", recorded)
	}
	if got := recorded[1].Body.(map[string]any)["message"]; got != "Title updated to: Título ñ😀" {
		t.Fatalf("set.title chat = %#v", got)
	}

	twitch.calls = nil
	if got, _ := twitchRaidHandler(ctx, call, []ast.Value{"@Friendly"}); got != "" {
		t.Fatalf("raid = %#v", got)
	}
	recorded = twitch.recorded()
	if len(recorded) != 2 || recorded[0].Query.Get("login") != "friendly" || recorded[1].Path != "raids" ||
		recorded[1].Query.Get("from_broadcaster_id") != "ch-ñ" || recorded[1].Query.Get("to_broadcaster_id") != "999" {
		t.Fatalf("raid calls = %+v", recorded)
	}
	if got, _ := twitchRaidHandler(ctx, call, []ast.Value{"nobody"}); got != "User not found" {
		t.Fatalf("raid missing target = %#v", got)
	}

	twitch.calls = nil
	if got, _ := twitchUnraidHandler(ctx, call, nil); got != "" {
		t.Fatalf("unraid = %#v", got)
	}
	recorded = twitch.recorded()
	if len(recorded) != 2 || recorded[0].Method != http.MethodDelete || recorded[0].Path != "raids" ||
		recorded[0].Query.Get("broadcaster_id") != "ch-ñ" || recorded[1].Body.(map[string]any)["message"] != "Raid cancelled!" {
		t.Fatalf("unraid calls = %+v", recorded)
	}

	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "search/categories" {
			return twitchTestResponse(503, `{"error":"Unavailable","message":"Search denied","status":503}`), nil
		}
		if call.Path == "channels" {
			return twitchTestResponse(400, `{"error":"BadRequest","message":"Title denied","status":400}`), nil
		}
		if call.Path == "raids" {
			return twitchTestResponse(400, `{"error":"BadRequest","message":"Raid denied","status":400}`), nil
		}
		if call.Path == "users" {
			return twitchTestResponse(200, `{"data":[{"id":"999","login":"friendly"}]}`), nil
		}
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	if got, _ := twitchSetGameHandler(ctx, call, []ast.Value{"Mortal"}); got != "Error finding game: Search denied" {
		t.Fatalf("set.game error = %#v", got)
	}
	if got, _ := twitchSetTitleHandler(ctx, call, []ast.Value{"x"}); got != "Error setting title: Title denied" {
		t.Fatalf("set.title error = %#v", got)
	}
	if got, _ := twitchRaidHandler(ctx, call, []ast.Value{"friendly"}); got != "Raid denied" {
		t.Fatalf("raid error = %#v", got)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(500, `{"message":"Internal failure"}`), nil
	}
	if got, _ := twitchUnraidHandler(ctx, call, nil); got != "Error cancelling raid: Internal failure" {
		t.Fatalf("unraid error = %#v", got)
	}
}

func TestPredictionActionHandlers(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	predictionPayload := func(status string) string {
		return `{"data":[{"id":"p1","title":"¿Ganamos? ñ","status":"` + status + `","outcomes":[{"id":"yes","title":"Sí","users":3,"channel_points":900},{"id":"no","title":"No","users":1,"channel_points":100}]}]}`
	}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "predictions" && call.Method == http.MethodGet {
			return twitchTestResponse(200, predictionPayload("ACTIVE")), nil
		}
		if call.Path == "predictions" && call.Method == http.MethodPatch {
			return twitchTestResponse(200, predictionPayload("LOCKED")), nil
		}
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	env := twitchTestEnv(twitch, nil)
	call := &ast.Call{Env: env, Context: twitchTestContext("ch-1")}
	if got, _ := twitchLockPredictionHandler(ctx, call, nil); got != "" {
		t.Fatalf("lock = %#v", got)
	}
	recorded := twitch.recorded()
	if len(recorded) != 2 || recorded[0].Method != http.MethodGet || recorded[1].Method != http.MethodPatch {
		t.Fatalf("lock calls = %+v", recorded)
	}
	if body := recorded[1].Body.(map[string]any); body["broadcaster_id"] != "ch-1" || body["id"] != "p1" || body["status"] != "LOCKED" {
		t.Fatalf("lock body = %#v", body)
	}
	// Already locked: no mutation.
	twitch.calls = nil
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, predictionPayload("LOCKED")), nil
	}
	if got, _ := twitchLockPredictionHandler(ctx, call, nil); got != "" || len(twitch.recorded()) != 1 {
		t.Fatalf("idempotent lock = %#v calls=%d", got, len(twitch.recorded()))
	}
	// Finished prediction is not active.
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, predictionPayload("RESOLVED")), nil
	}
	if got, _ := twitchLockPredictionHandler(ctx, call, nil); !strings.Contains(ValueString(got), "no active prediction") {
		t.Fatalf("resolved lock = %#v", got)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	if got, _ := twitchLockPredictionHandler(ctx, call, nil); !strings.Contains(ValueString(got), "Prediction not found") {
		t.Fatalf("missing lock = %#v", got)
	}

	twitch.calls = nil
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Method == http.MethodPatch {
			return twitchTestResponse(200, predictionPayload("RESOLVED")), nil
		}
		return twitchTestResponse(200, predictionPayload("LOCKED")), nil
	}
	if got, _ := twitchEndPredictionHandler(ctx, call, []ast.Value{"2"}); got != "" {
		t.Fatalf("end by number = %#v", got)
	}
	recorded = twitch.recorded()
	if body := recorded[1].Body.(map[string]any); body["status"] != "RESOLVED" || body["winning_outcome_id"] != "no" {
		t.Fatalf("end number body = %#v", body)
	}
	twitch.calls = nil
	if got, _ := twitchEndPredictionHandler(ctx, call, []ast.Value{"sí"}); got != "" {
		t.Fatalf("end by title = %#v", got)
	}
	recorded = twitch.recorded()
	if body := recorded[1].Body.(map[string]any); body["winning_outcome_id"] != "yes" {
		t.Fatalf("end title body = %#v", body)
	}
	for _, raw := range []string{"", "007", "0", "1.2"} {
		var args []ast.Value
		if raw != "" {
			args = []ast.Value{raw}
		}
		if got, _ := twitchEndPredictionHandler(ctx, call, args); !strings.Contains(ValueString(got), "Usage:") && !strings.Contains(ValueString(got), "valid option number") {
			t.Fatalf("end %q = %#v", raw, got)
		}
	}
	if got, _ := twitchEndPredictionHandler(ctx, call, []ast.Value{"3"}); !strings.Contains(ValueString(got), "between 1 and 2") {
		t.Fatalf("out of range = %#v", got)
	}
	if got, _ := twitchEndPredictionHandler(ctx, call, []ast.Value{"maybe"}); !strings.Contains(ValueString(got), "exact option title") {
		t.Fatalf("unknown title = %#v", got)
	}
	// Ambiguous titles.
	ambiguousPayload := `{"data":[{"id":"p1","title":"Q","status":"ACTIVE","outcomes":[{"id":"a","title":"Yes"},{"id":"b","title":"yes"}]}]}`
	twitch.calls = nil
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, ambiguousPayload), nil
	}
	if got, _ := twitchEndPredictionHandler(ctx, call, []ast.Value{"yes"}); !strings.Contains(ValueString(got), "ambiguous") || len(twitch.recorded()) != 1 {
		t.Fatalf("ambiguous end = %#v calls=%d", got, len(twitch.recorded()))
	}
	// Provider errors on lookup and end.
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(503, `{"error":"Unavailable","message":"Twitch unavailable","status":503}`), nil
	}
	if got, _ := twitchCancelPredictionHandler(ctx, call, nil); got != "Error cancelling prediction: Twitch unavailable" {
		t.Fatalf("cancel error = %#v", got)
	}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Method == http.MethodGet {
			return twitchTestResponse(200, predictionPayload("LOCKED")), nil
		}
		return twitchTestResponse(400, `{"error":"BadRequest","message":"Twitch rejected the request","status":400}`), nil
	}
	if got, _ := twitchEndPredictionHandler(ctx, call, []ast.Value{"1"}); !strings.Contains(ValueString(got), "Twitch rejected the request") {
		t.Fatalf("end provider error = %#v", got)
	}
	// Formatting.
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, predictionPayload("ACTIVE")), nil
	}
	got, _ := twitchGetPredictionHandler(ctx, call, nil)
	text := ValueString(got)
	if !strings.Contains(text, "Question: ¿Ganamos? ñ") || !strings.Contains(text, "1: Sí") || !strings.Contains(text, "2: No") {
		t.Fatalf("get.prediction = %q", text)
	}
	// Start prediction validation and request body.
	if got, _ := twitchStartPredictionHandler(ctx, call, nil); !strings.Contains(ValueString(got), "Usage:") {
		t.Fatalf("empty start.prediction = %#v", got)
	}
	if got, _ := twitchStartPredictionHandler(ctx, call, []ast.Value{"title;Only;30"}); !strings.Contains(ValueString(got), "Invalid prediction format") {
		t.Fatalf("invalid start.prediction = %#v", got)
	}
	twitch.calls = nil
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, predictionPayload("ACTIVE")), nil
	}
	if got, _ := twitchStartPredictionHandler(ctx, call, []ast.Value{"¿Sí?;Sí/No;120"}); got != "" {
		t.Fatalf("start.prediction = %#v", got)
	}
	recorded = twitch.recorded()
	if len(recorded) != 1 || recorded[0].Method != http.MethodPost || recorded[0].Path != "predictions" {
		t.Fatalf("start.prediction calls = %+v", recorded)
	}
	body := recorded[0].Body.(map[string]any)
	if body["title"] != "¿Sí?" || body["prediction_window"] != float64(120) {
		t.Fatalf("start.prediction body = %#v", body)
	}
	if outcomes, ok := body["outcomes"].([]map[string]any); !ok || len(outcomes) != 2 || outcomes[0]["title"] != "Sí" {
		t.Fatalf("start.prediction outcomes = %#v", body["outcomes"])
	}
}

func TestPollActionHandlersCancelMarkerAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	pollPayload := func(status string) string {
		return `{"data":[{"id":"poll1","title":"¿Siguiente juego? ñ","status":"` + status + `","broadcaster_id":"ch-1","broadcaster_login":"canal","choices":[{"id":"a","title":"A","votes":8},{"id":"b","title":"B","votes":3}]}]}`
	}
	redisClient := newTwitchTestRedis()
	env := twitchTestEnv(twitch, redisClient)
	call := &ast.Call{Env: env, Context: twitchTestContext("ch-1")}
	// get.poll formatting and active preference.
	pollObject := func(status string) string {
		return strings.TrimSuffix(strings.TrimPrefix(pollPayload(status), `{"data":[`), `]}`)
	}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "polls" && call.Method == http.MethodGet {
			return twitchTestResponse(200, `{"data":[`+pollObject("ARCHIVED")+`,`+pollObject("ACTIVE")+`]}`), nil
		}
		return twitchTestResponse(200, pollPayload("ACTIVE")), nil
	}
	got, _ := twitchGetPollHandler(ctx, call, nil)
	if text := ValueString(got); !strings.Contains(text, "¿Siguiente juego? ñ") || !strings.Contains(text, "1: A (8 votes)") || !strings.Contains(text, "Status: ACTIVE") {
		t.Fatalf("get.poll = %q", text)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	if got, _ := twitchGetPollHandler(ctx, call, nil); !strings.Contains(ValueString(got), "Poll not found") {
		t.Fatalf("missing poll = %#v", got)
	}
	// start.poll validation and launch.
	if got, _ := twitchStartPollHandler(ctx, call, nil); !strings.Contains(ValueString(got), "Usage:") {
		t.Fatalf("empty start.poll = %#v", got)
	}
	if got, _ := twitchStartPollHandler(ctx, call, []ast.Value{"title;A/;30"}); !strings.Contains(ValueString(got), "Invalid poll format") {
		t.Fatalf("single option = %#v", got)
	}
	if got, _ := twitchStartPollHandler(ctx, call, []ast.Value{"title;A/B;30;1000001"}); !strings.Contains(ValueString(got), "Channel Points per vote") {
		t.Fatalf("bad points = %#v", got)
	}
	twitch.calls = nil
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, pollPayload("ACTIVE")), nil
	}
	if got, _ := twitchStartPollHandler(ctx, call, []ast.Value{"¿Mapa? ñ;Nuke/Mirage;30;100"}); got != "" {
		t.Fatalf("start.poll = %#v", got)
	}
	recorded := twitch.recorded()
	if len(recorded) != 1 || recorded[0].Method != http.MethodPost || recorded[0].Path != "polls" || recorded[0].Auth.Kind != platform.TwitchAuthStreamer {
		t.Fatalf("start.poll calls = %+v", recorded)
	}
	body := recorded[0].Body.(map[string]any)
	if body["title"] != "¿Mapa? ñ" || body["duration"] != float64(30) || body["channel_points_voting_enabled"] != true || body["channel_points_per_vote"] != int64(100) {
		t.Fatalf("start.poll body = %#v", body)
	}
	if _, ok := redisClient.hashes["twitch:ch-1:poll:snapshot"]; !ok {
		t.Fatalf("start.poll should forget the poll snapshot: %#v", redisClient.hashes)
	}

	// end.poll archives.
	twitch.calls = nil
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Method == http.MethodPatch {
			return twitchTestResponse(200, pollPayload("ARCHIVED")), nil
		}
		return twitchTestResponse(200, pollPayload("ACTIVE")), nil
	}
	if got, _ := twitchEndPollHandler(ctx, call, nil); got != "" {
		t.Fatalf("end.poll = %#v", got)
	}
	recorded = twitch.recorded()
	if len(recorded) != 2 || recorded[1].Body.(map[string]any)["status"] != "ARCHIVED" {
		t.Fatalf("end.poll calls = %+v", recorded)
	}

	// cancel.poll marks before calling Twitch and keeps the canceled marker when Twitch has no answer.
	redisClient.data = make(map[string]string)
	twitch.calls = nil
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Method == http.MethodPatch {
			return twitchTestResponse(200, pollPayload("TERMINATED")), nil
		}
		return twitchTestResponse(200, pollPayload("ACTIVE")), nil
	}
	if got, _ := twitchCancelPollHandler(ctx, call, nil); got != "" {
		t.Fatalf("cancel.poll = %#v", got)
	}
	if value := redisClient.data["twitch:ch-1:poll:canceled:poll1"]; value != "1" || redisClient.ttls["twitch:ch-1:poll:canceled:poll1"] != 7*24*time.Hour {
		t.Fatalf("cancel marker = %q ttl=%v", value, redisClient.ttls["twitch:ch-1:poll:canceled:poll1"])
	}
	// Twitch 4xx refusal unmarks the canceled poll and returns the error text.
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Method == http.MethodPatch {
			return twitchTestResponse(400, `{"error":"BadRequest","message":"Poll already ended","status":400}`), nil
		}
		return twitchTestResponse(200, pollPayload("ACTIVE")), nil
	}
	if got, _ := twitchCancelPollHandler(ctx, call, nil); got != "Error cancelling poll: Poll already ended" {
		t.Fatalf("cancel refusal = %#v", got)
	}
	if _, exists := redisClient.data["twitch:ch-1:poll:canceled:poll1"]; exists {
		t.Fatalf("4xx refusal should unmark canceled poll: %#v", redisClient.data)
	}
	// No status / server error stays marked.
	redisClient.data = make(map[string]string)
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Method == http.MethodPatch {
			return twitchTestResponse(500, `{"message":"Internal server error"}`), nil
		}
		return twitchTestResponse(200, pollPayload("ACTIVE")), nil
	}
	if got, _ := twitchCancelPollHandler(ctx, call, nil); !strings.Contains(ValueString(got), "Internal server error") {
		t.Fatalf("cancel server error = %#v", got)
	}
	if redisClient.data["twitch:ch-1:poll:canceled:poll1"] != "1" {
		t.Fatalf("5xx refusal must keep marker: %#v", redisClient.data)
	}
	// Provider error on lookup and lookup timeout paths.
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(503, `{"error":"Unavailable","message":"Twitch unavailable","status":503}`), nil
	}
	if got, _ := twitchCancelPollHandler(ctx, call, nil); got != "Error cancelling poll: Twitch unavailable" {
		t.Fatalf("cancel lookup error = %#v", got)
	}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Method == http.MethodPatch {
			return twitchTestResponse(200, pollPayload("ARCHIVED")), nil
		}
		return twitchTestResponse(200, pollPayload("ACTIVE")), nil
	}
	if got, _ := twitchEndPollHandler(ctx, call, nil); got != "" {
		t.Fatalf("end.poll trailing = %#v", got)
	}
}

func TestADAndAIHandlers(t *testing.T) {
	ctx := context.Background()
	call := &ast.Call{Env: &platform.Env{}, Context: twitchTestContext("ch-1")}
	call.Context.EventData = map[string]any{"duration_seconds": 30}
	if got, _ := twitchADHandler(ctx, call, nil); got != "30" {
		t.Fatalf("ad = %#v", got)
	}
	call.Context.EventData = map[string]any{"duration_seconds": 0}
	if got, _ := twitchADHandler(ctx, call, nil); got != "0" {
		t.Fatalf("ad zero = %#v", got)
	}
	call.Context.EventData = nil
	if got, _ := twitchADHandler(ctx, call, nil); got != "0" {
		t.Fatalf("ad absent = %#v", got)
	}
	if got, _ := twitchAIHandler(ctx, call, nil); got != "[AI: No prompt provided]" {
		t.Fatalf("ai no prompt = %#v", got)
	}
	call.Env.Cache = &twitchTestCacheProvider{err: io.EOF}
	if got, _ := twitchAIHandler(ctx, call, []ast.Value{"hola ñ"}); got != "[AI: Streamer context unavailable]" {
		t.Fatalf("ai no streamer = %#v", got)
	}

	fixture := newAIFixtureRedis()
	fixture.data["twitch:ch-1:chatbot:personality"] = `{"channelID":"ch-1","channel":"Miya","enabled":true,"personality":"You are a pirate.","rules":["Be respectful"],"learningConfig":{"semanticChatHistoryEnabled":false},"memoryPolicy":{"allowSensitiveMemories":false,"allowUserPreferenceMemories":false,"allowRunningJokes":true}}`
	fixture.hashes["accounts:twitch:ch-1:data"] = map[string]string{
		"id": "ch-1", "name": "Miya", "plan_tier": "free", "polar_sh_customer_id": "",
	}
	doer := &twitchTestDoer{}
	doer.handler = func(request *http.Request, body []byte) (*http.Response, error) {
		if request.URL.String() == "https://openrouter.ai/api/v1/chat/completions" {
			if request.Method != http.MethodPost {
				t.Fatalf("AI request = %s %s", request.Method, request.URL)
			}
			if request.Header.Get("Authorization") != "Bearer fixture-key" {
				t.Fatalf("AI auth header = %q", request.Header.Get("Authorization"))
			}
			if !strings.Contains(string(body), "hola ñ😀") || !strings.Contains(string(body), "You are a pirate.") || !strings.Contains(string(body), `"tools":[`) {
				t.Fatalf("AI body = %s", body)
			}
			return twitchTestJSONDoerResponse(200, `{"choices":[{"message":{"content":"Respuesta ñ😀 $ % *"}}]}`), nil
		}
		if strings.Contains(request.URL.Path, "/embeddings") {
			return twitchTestJSONDoerResponse(400, `{"error":{"message":"fixture embedding unavailable"}}`), nil
		}
		t.Fatalf("unexpected AI request = %s %s", request.Method, request.URL)
		return nil, nil
	}
	strictMongo := &aiStrictMongo{}
	env := &platform.Env{
		Vars:  platform.MapVars{"OPENROUTER_API_KEY": "fixture-key"},
		Log:   &twitchTestLogger{},
		Clock: newTwitchTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)),
		HTTP:  doer,
		Cache: &twitchTestCacheProvider{client: fixture},
		Mongo: strictMongo,
	}
	failed, message := twitchExecuteAICommand(ctx, env, "ch-1", "hola ñ😀")
	if failed || message != `Respuesta ñ😀 \$ \% \*` {
		t.Fatalf("ai response = %v, %q", failed, message)
	}
	doer.handler = func(request *http.Request, body []byte) (*http.Response, error) {
		if request.URL.String() == "https://openrouter.ai/api/v1/chat/completions" {
			return twitchTestJSONDoerResponse(500, `{"error":{"message":"Fixture denied"}}`), nil
		}
		if strings.Contains(request.URL.Path, "/embeddings") {
			return twitchTestJSONDoerResponse(400, `{"error":{"message":"fixture embedding unavailable"}}`), nil
		}
		t.Fatalf("unexpected AI request = %s %s", request.Method, request.URL)
		return nil, nil
	}
	failed, message = twitchExecuteAICommand(ctx, env, "ch-1", "hola")
	if !failed || message != "OpenRouter API error: 500 Internal Server Error" {
		t.Fatalf("ai provider error = %v, %q", failed, message)
	}
	failed, message = twitchExecuteAICommand(ctx, &platform.Env{}, "ch-1", "hola")
	if !failed || message != "[AI: Connection error]" {
		t.Fatalf("ai missing key = %v, %q", failed, message)
	}
	if len(strictMongo.calls) != 0 {
		t.Fatalf("unexpected live Mongo attempts: %#v", strictMongo.calls)
	}
}

type aiStrictMongo struct {
	calls []string
}

func (m *aiStrictMongo) Database(_ context.Context, caller string) (*mongo.Database, error) {
	m.calls = append(m.calls, caller)
	return nil, errors.New("fixture mongodb unavailable")
}

type aiFixtureRedis struct {
	redis.UniversalClient
	data   map[string]string
	hashes map[string]map[string]string
	ttls   map[string]time.Duration
	hincr  map[string]map[string]int64
}

func newAIFixtureRedis() *aiFixtureRedis {
	return &aiFixtureRedis{
		data:   map[string]string{},
		hashes: map[string]map[string]string{},
		ttls:   map[string]time.Duration{},
		hincr:  map[string]map[string]int64{},
	}
}

func aiFixtureContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (r *aiFixtureRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	cmd := redis.NewStringCmd(aiFixtureContext(ctx))
	value, ok := r.data[key]
	if !ok {
		cmd.SetErr(redis.Nil)
		return cmd
	}
	cmd.SetVal(value)
	return cmd
}

func (r *aiFixtureRedis) Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd {
	cmd := redis.NewStatusCmd(aiFixtureContext(ctx))
	switch typed := value.(type) {
	case string:
		r.data[key] = typed
	case []byte:
		r.data[key] = string(typed)
	default:
		r.data[key] = ""
	}
	r.ttls[key] = expiration
	cmd.SetVal("OK")
	return cmd
}

func (r *aiFixtureRedis) Del(ctx context.Context, keys ...string) *redis.IntCmd {
	cmd := redis.NewIntCmd(aiFixtureContext(ctx))
	var removed int64
	for _, key := range keys {
		if _, ok := r.data[key]; ok {
			delete(r.data, key)
			removed++
		}
		if _, ok := r.hashes[key]; ok {
			delete(r.hashes, key)
			removed++
		}
	}
	cmd.SetVal(removed)
	return cmd
}

func (r *aiFixtureRedis) Exists(ctx context.Context, keys ...string) *redis.IntCmd {
	cmd := redis.NewIntCmd(aiFixtureContext(ctx))
	var count int64
	for _, key := range keys {
		if _, ok := r.data[key]; ok {
			count++
			continue
		}
		if _, ok := r.hashes[key]; ok {
			count++
		}
	}
	cmd.SetVal(count)
	return cmd
}

func (r *aiFixtureRedis) HIncrBy(ctx context.Context, key, field string, incr int64) *redis.IntCmd {
	cmd := redis.NewIntCmd(aiFixtureContext(ctx))
	if r.hincr[key] == nil {
		r.hincr[key] = map[string]int64{}
	}
	r.hincr[key][field] += incr
	cmd.SetVal(r.hincr[key][field])
	return cmd
}

func (r *aiFixtureRedis) Expire(ctx context.Context, key string, expiration time.Duration) *redis.BoolCmd {
	cmd := redis.NewBoolCmd(aiFixtureContext(ctx))
	r.ttls[key] = expiration
	cmd.SetVal(true)
	return cmd
}

func (r *aiFixtureRedis) LRange(ctx context.Context, key string, start, stop int64) *redis.StringSliceCmd {
	cmd := redis.NewStringSliceCmd(aiFixtureContext(ctx))
	cmd.SetVal([]string{})
	return cmd
}

func (r *aiFixtureRedis) HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd {
	cmd := redis.NewMapStringStringCmd(aiFixtureContext(ctx))
	if hash := r.hashes[key]; hash != nil {
		copied := make(map[string]string, len(hash))
		for field, value := range hash {
			copied[field] = value
		}
		cmd.SetVal(copied)
		return cmd
	}
	cmd.SetVal(map[string]string{})
	return cmd
}

func (r *aiFixtureRedis) Eval(ctx context.Context, _ string, _ []string, _ ...any) *redis.Cmd {
	cmd := redis.NewCmd(aiFixtureContext(ctx))
	cmd.SetVal(int64(1))
	return cmd
}

func TestTwitchSubsAuthFailureAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitchint.AuthError{
			Kind:    platform.TwitchAuthStreamer,
			Status:  403,
			Message: "streamer reauth",
		}
	}
	env := twitchTestEnv(twitch, nil)
	result := twitchGetChannelSubscriptions(ctx, env, "canal-ñ😀")
	if !result.Err || result.Status != 403 || result.Type != "permission_error" || result.Message != "streamer reauth" {
		t.Fatalf("subscriptions auth failure = %+v", result)
	}
	calls := twitch.recorded()
	if len(calls) != 1 || calls[0].Path != "subscriptions" || calls[0].Query.Get("broadcaster_id") != "canal-ñ😀" ||
		calls[0].Auth.Kind != platform.TwitchAuthStreamer || calls[0].Auth.ChannelID != "canal-ñ😀" {
		t.Fatalf("subscriptions auth call = %+v", calls)
	}

	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(401, `{"error":"Unauthorized","status":401,"message":"Fixture denied"}`), nil
	}
	result = twitchGetChannelSubscriptions(ctx, env, "canal-ñ😀")
	if !result.Err || result.Status != 401 || result.Type != "Unauthorized" || result.Message != "Fixture denied" {
		t.Fatalf("subscriptions provider error = %+v", result)
	}
}

func TestVoiceResolutionAndHandlerErrors(t *testing.T) {
	favorites := []twitchFishVoiceFavorite{
		{ID: "favorite-id", Name: "Voz Favorita ñ😀", Alias: "voz_ñ"},
	}
	if key, label, ok := twitchResolveAccountVoice("GOJO", favorites); !ok || key != "gojo" || label != "gojo" {
		t.Fatalf("built-in voice = %q %q %v", key, label, ok)
	}
	if key, _, ok := twitchResolveAccountVoice("rias gremory", favorites); !ok || key != "rias_gremory" {
		t.Fatalf("space alias = %q %v", key, ok)
	}
	if key, label, ok := twitchResolveAccountVoice("VOZ_Ñ", favorites); !ok || key != "favorite-id" || label != "Voz Favorita ñ😀" {
		t.Fatalf("favorite alias = %q %q %v", key, label, ok)
	}
	if key, label, ok := twitchResolveAccountVoice("  voz favorita ñ😀 ", favorites); !ok || key != "favorite-id" || label != "Voz Favorita ñ😀" {
		t.Fatalf("favorite name = %q %q %v", key, label, ok)
	}
	if _, _, ok := twitchResolveAccountVoice("unknown", favorites); ok {
		t.Fatal("unknown voice resolved")
	}
	gender, override := twitchStandardVoiceChoice(map[string]any{
		"provider": "kokoro",
		"voices":   map[string]any{"kokoroDefault": "af_heart"},
	})
	if gender != "female" || override != nil {
		t.Fatalf("legacy featured = %q %#v", gender, override)
	}
	gender, override = twitchStandardVoiceChoice(map[string]any{
		"provider": "kokoro",
		"voices":   map[string]any{"kokoroDefault": "af_sky"},
	})
	if gender != "male" || override != "af_sky" {
		t.Fatalf("legacy override = %q %#v", gender, override)
	}
	gender, override = twitchStandardVoiceChoice(map[string]any{
		"provider": "fish",
		"voices":   map[string]any{"gender": "female", "override": "not-valid"},
	})
	if gender != "female" || override != nil {
		t.Fatalf("sanitized override = %q %#v", gender, override)
	}

	ctx := context.Background()
	call := &ast.Call{Env: &platform.Env{}, Context: twitchTestContext("ch-1")}
	if got, _ := twitchSetVoiceHandler(ctx, call, nil); got != "Usage: $(set.voice voice_name)" {
		t.Fatalf("voice usage = %#v", got)
	}
	if got, _ := twitchSetVoiceHandler(ctx, call, []ast.Value{"gojo"}); got != "Error: Unable to change the TTS voice right now." {
		t.Fatalf("voice storage error = %#v", got)
	}
}
