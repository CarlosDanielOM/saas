package functions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func TestParseClipOptions(t *testing.T) {
	empty := twitchParseClipOptions("   ")
	if empty.Duration != nil || empty.Title != nil {
		t.Fatalf("empty options = %+v", empty)
	}
	titleOnly := twitchParseClipOptions("Epic win ñ😀")
	if titleOnly.Duration != nil || titleOnly.Title == nil || *titleOnly.Title != "Epic win ñ😀" {
		t.Fatalf("title only = %+v", titleOnly)
	}
	if options := twitchParseClipOptions("30   Mi clip ñ😀"); options.Duration == nil || *options.Duration != 30 ||
		options.Title == nil || *options.Title != "Mi clip ñ😀" {
		t.Fatalf("duration title = %+v", options)
	}
	if options := twitchParseClipOptions("3 too short"); options.Duration == nil || *options.Duration != 30 ||
		options.Title == nil || *options.Title != "too short" {
		t.Fatalf("short duration fallback = %+v", options)
	}
	if options := twitchParseClipOptions("120 too long"); options.Duration == nil || *options.Duration != 30 ||
		options.Title == nil || *options.Title != "too long" {
		t.Fatalf("long duration fallback = %+v", options)
	}
	if options := twitchParseClipOptions("15"); options.Duration == nil || *options.Duration != 15 || options.Title != nil {
		t.Fatalf("duration only = %+v", options)
	}
	if options := twitchParseClipOptions("0x10 hex clip"); options.Duration == nil || *options.Duration != 16 ||
		options.Title == nil || *options.Title != "hex clip" {
		t.Fatalf("hex duration = %+v", options)
	}
	if options := twitchParseClipOptions("NaN title"); options.Duration != nil || options.Title == nil || *options.Title != "NaN title" {
		t.Fatalf("NaN is a title = %+v", options)
	}
}

func TestCreateClipHandlerAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path != "clips" || call.Method != http.MethodPost || call.Auth.Kind != platform.TwitchAuthBot {
			t.Fatalf("unexpected clip call %+v", call)
		}
		return twitchTestResponse(202, `{"data":[{"id":"ClipAbc123"}]}`), nil
	}
	call := &ast.Call{Env: twitchTestEnv(twitch, nil), Context: twitchTestContext("ch-1")}
	got, _ := twitchCreateClipHandler(ctx, call, []ast.Value{"30   Mi clip ñ😀"})
	if got != "https://clips.twitch.tv/ClipAbc123" {
		t.Fatalf("create.clip = %#v", got)
	}
	recorded := twitch.recorded()
	if len(recorded) != 1 || recorded[0].Query.Get("broadcaster_id") != "ch-1" ||
		recorded[0].Query.Get("duration") != "30" || recorded[0].Query.Get("title") != "Mi clip ñ😀" {
		t.Fatalf("create.clip call = %+v", recorded)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(404, `{"error":"Not Found","message":"Not live"}`), nil
	}
	if got, _ := twitchCreateClipHandler(ctx, call, nil); got != "" {
		t.Fatalf("not live create.clip = %#v", got)
	}
	result := twitchCreateClip(ctx, twitchTestEnv(twitch, nil), "ch-1", twitchClipOptions{})
	if !result.Err || result.Status != 404 || result.Type != "broadcaster_not_live" {
		t.Fatalf("not live result = %+v", result)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(500, `{"error":"Internal","message":"Fixture denied"}`), nil
	}
	result = twitchCreateClip(ctx, twitchTestEnv(twitch, nil), "ch-1", twitchClipOptions{})
	if !result.Err || result.Message != "Fixture denied" || result.Status != 500 {
		t.Fatalf("provider error result = %+v", result)
	}
	if got, _ := twitchCreateClipHandler(ctx, call, nil); got != "" {
		t.Fatalf("provider error handler = %#v", got)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(202, `{"data":[]}`), nil
	}
	result = twitchCreateClip(ctx, twitchTestEnv(twitch, nil), "ch-1", twitchClipOptions{})
	if !result.Err || result.Status != 500 || result.Type != "clip_id_missing" {
		t.Fatalf("missing clip id result = %+v", result)
	}
}

func TestGetChannelClipsCacheUTF8AndProviderErrors(t *testing.T) {
	ctx := context.Background()
	redisClient := newTwitchTestRedis()
	twitch := &twitchTestTwitch{}
	clipsBody := `{"data":[{"id":"c1","url":"https://clips.twitch.tv/c1","title":"Clip ñ😀 <x>","duration":12,"game_id":"g1"}]}`
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path != "clips" || call.Method != http.MethodGet || call.Auth.Kind != platform.TwitchAuthApp {
			t.Fatalf("unexpected clips call %+v", call)
		}
		return twitchTestResponse(200, clipsBody), nil
	}
	env := twitchTestEnv(twitch, redisClient)
	result := twitchGetChannelClips(ctx, env, "ch-1", nil, false)
	if result.Err || len(result.Items) != 1 || twitchStringField(result.Items[0], "title") != "Clip ñ😀 <x>" {
		t.Fatalf("clips result = %+v", result)
	}
	recorded := twitch.recorded()
	if len(recorded) != 1 || recorded[0].Query.Get("broadcaster_id") != "ch-1" || recorded[0].Query.Get("first") != "50" {
		t.Fatalf("clips call = %+v", recorded)
	}
	cached := redisClient.data["twitch:ch-1:clips"]
	if !strings.Contains(cached, "Clip ñ😀 <x>") {
		t.Fatalf("cache value escaped or missing UTF-8: %s", cached)
	}
	if redisClient.ttls["twitch:ch-1:clips"] != 5*time.Hour {
		t.Fatalf("clips cache ttl = %v", redisClient.ttls["twitch:ch-1:clips"])
	}
	second := twitchGetChannelClips(ctx, env, "ch-1", nil, false)
	if second.Err || len(second.Items) != 1 || len(twitch.recorded()) != 1 {
		t.Fatalf("cached clips = %+v calls=%d", second, len(twitch.recorded()))
	}
	amount := 0
	twitch.calls = nil
	skipCache := twitchGetChannelClips(ctx, env, "ch-1", &amount, true)
	if skipCache.Err || len(twitch.recorded()) != 1 || twitch.recorded()[0].Query.Get("first") != "" {
		t.Fatalf("skip cache clips = %+v calls=%+v", skipCache, twitch.recorded())
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(503, `{"error":"Unavailable","message":"Clips denied"}`), nil
	}
	redisClient.data = make(map[string]string)
	failed := twitchGetChannelClips(ctx, env, "ch-1", nil, false)
	if !failed.Err || failed.Message != "Clips denied" {
		t.Fatalf("provider error clips = %+v", failed)
	}
	redisClient.setErr = io.EOF
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(200, clipsBody), nil
	}
	if failed := twitchGetChannelClips(ctx, env, "ch-1", nil, true); !failed.Err || failed.Message != "Internal server error" {
		t.Fatalf("cache write error clips = %+v", failed)
	}
}

func TestCheckConnectionAndRequestClip(t *testing.T) {
	ctx := context.Background()
	redisClient := newTwitchTestRedis()
	env := twitchTestEnv(nil, redisClient)
	if twitchCheckClipConnection(ctx, env, "ch") {
		t.Fatal("connection without key reported true")
	}
	if result := twitchRequestClip(ctx, env, "ch", "streamer", twitchClipRequestData{ClipURL: "https://clips.twitch.tv/c1", Duration: 12}, false); !result.Err || result.Message != "OBS not connected - cannot show clips" {
		t.Fatalf("disconnected requestClip = %+v", result)
	}
	redisClient.data["twitch:ch:clips:connected"] = "1"
	result := twitchRequestClip(ctx, env, "ch", "streamer", twitchClipRequestData{
		ClipURL:       "https://clips.twitch.tv/c1",
		Duration:      12,
		Title:         "Título ñ😀",
		Game:          "Juego ñ",
		Streamer:      "Streamer",
		StreamerLogin: "streamer",
		ProfileImage:  "img",
		Description:   "desc ñ",
		StreamerColor: "#fff",
		Timestamp:     1,
	}, false)
	if result.Err || result.ClipID == "" {
		t.Fatalf("requestClip = %+v", result)
	}
	clipID := result.ClipID
	dataKey := "twitch:ch:clips:queue:data:" + clipID
	raw := redisClient.data[dataKey]
	var queued map[string]any
	if err := json.Unmarshal([]byte(raw), &queued); err != nil {
		t.Fatalf("queued json: %v (%s)", err, raw)
	}
	if queued["clipID"] != clipID || queued["clipUrl"] != "https://clips.twitch.tv/c1" || queued["title"] != "Título ñ😀" ||
		queued["duration"] != float64(12) || queued["profileImage"] != "img" {
		t.Fatalf("queued payload = %#v", queued)
	}
	if _, ok := redisClient.zsets["twitch:ch:clips:queue"][clipID]; !ok {
		t.Fatalf("queue zset missing clip: %#v", redisClient.zsets)
	}
	if len(redisClient.published) != 1 || redisClient.published[0].Channel != "twitch:ch:clip:request" {
		t.Fatalf("published = %+v", redisClient.published)
	}
	var published map[string]any
	if err := json.Unmarshal([]byte(redisClient.published[0].Message), &published); err != nil {
		t.Fatalf("published json: %v", err)
	}
	if published["clipID"] != clipID || published["game"] != "Juego ñ" || published["streamerColor"] != "#fff" {
		t.Fatalf("published payload = %#v", published)
	}
	// Non-empty queue with processing holds autoProcess false: no publish.
	redisClient.zsets["twitch:ch:clips:queue"]["other"] = 1
	redisClient.data["twitch:ch:clip:processing"] = "1"
	redisClient.published = nil
	custom := twitchClipRequestData{ClipID: "FIXED1", ClipURL: "https://clips.twitch.tv/x", Duration: 5}
	held := twitchRequestClip(ctx, env, "ch", "streamer", custom, false)
	if held.Err || held.ClipID != "FIXED1" || len(redisClient.published) != 0 {
		t.Fatalf("held requestClip = %+v published=%+v", held, redisClient.published)
	}
}

func TestShowClipHandlerEndToEndAndErrors(t *testing.T) {
	ctx := context.Background()
	redisClient := newTwitchTestRedis()
	redisClient.data["twitch:ch:clips:connected"] = "1"
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "users":
			if call.Query.Get("login") == "streamer" {
				return twitchTestResponse(200, `{"data":[{"id":"streamer-id","login":"streamer","display_name":"Streamer ñ😀","profile_image_url":"img","description":"desc ñ"}]}`), nil
			}
			return twitchTestResponse(200, `{"data":[]}`), nil
		case "channels":
			return twitchTestResponse(200, `{"data":[{"id":"streamer-id","broadcaster_name":"Streamer ñ","broadcaster_login":"streamer","title":"Título ñ😀"}]}`), nil
		case "clips":
			return twitchTestResponse(200, `{"data":[{"id":"clip-1","url":"https://clips.twitch.tv/clip-1","title":"Clip ñ","duration":12,"game_id":"g1"}]}`), nil
		case "chat/color":
			return twitchTestResponse(200, `{"data":[{"user_id":"streamer-id","color":"#aabbcc"}]}`), nil
		case "games":
			return twitchTestResponse(200, `{"data":[{"id":"g1","name":"Juego ñ😀"}]}`), nil
		default:
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
	}
	env := twitchTestEnv(twitch, redisClient)
	call := &ast.Call{Env: env, Context: twitchTestContext("ch")}
	if got, _ := twitchShowClipHandler(ctx, call, []ast.Value{"@Streamer"}); got != "" {
		t.Fatalf("show.clip = %#v", got)
	}
	recorded := twitch.recorded()
	if len(recorded) != 5 {
		t.Fatalf("show.clip calls = %+v", recorded)
	}
	keys := make([]string, 0, len(recorded))
	for _, item := range recorded {
		keys = append(keys, item.Method+":"+item.Path)
	}
	if strings.Join(keys, ",") != "GET:users,GET:channels,GET:clips,GET:chat/color,GET:games" {
		t.Fatalf("show.clip call order = %v", keys)
	}
	var queueKey string
	for key := range redisClient.data {
		if strings.HasPrefix(key, "twitch:ch:clips:queue:data:") {
			queueKey = key
		}
	}
	if queueKey == "" {
		t.Fatalf("show.clip did not queue clip: %#v", redisClient.data)
	}
	var queued map[string]any
	if err := json.Unmarshal([]byte(redisClient.data[queueKey]), &queued); err != nil {
		t.Fatalf("queued json: %v", err)
	}
	if queued["clipUrl"] != "https://clips.twitch.tv/clip-1" || queued["title"] != "Título ñ😀" ||
		queued["game"] != "Juego ñ😀" || queued["streamer"] != "Streamer ñ😀" ||
		queued["streamerColor"] != "#aabbcc" || queued["description"] != "desc ñ" {
		t.Fatalf("queued clip = %#v", queued)
	}
	if _, shown := redisClient.sets["twitch:streamer-id:clips:shown"]["clip-1"]; !shown {
		t.Fatalf("shown set missing clip: %#v", redisClient.sets)
	}
	if redisClient.ttls["twitch:streamer-id:clips:shown"] != 24*time.Hour {
		t.Fatalf("shown ttl = %v", redisClient.ttls["twitch:streamer-id:clips:shown"])
	}
	if len(redisClient.published) != 1 {
		t.Fatalf("published = %+v", redisClient.published)
	}

	// Invalid target is a silent no-op and never reads clips.
	twitch.calls = nil
	redisClient.data = map[string]string{"twitch:ch:clips:connected": "1"}
	if got, _ := twitchShowClipHandler(ctx, call, []ast.Value{"not valid"}); got != "" || len(twitch.recorded()) != 0 {
		t.Fatalf("invalid show.clip = %#v calls=%d", got, len(twitch.recorded()))
	}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "users" {
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	if got, _ := twitchShowClipHandler(ctx, call, []ast.Value{"nobody"}); got != "" || len(twitch.recorded()) != 1 {
		t.Fatalf("missing target show.clip = %#v calls=%d", got, len(twitch.recorded()))
	}

	// Failed color lookup skips queueing entirely.
	redisClient.data = map[string]string{"twitch:ch:clips:connected": "1"}
	redisClient.zsets = make(map[string]map[string]float64)
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "chat/color" {
			return twitchTestResponse(503, `{"error":"Unavailable","message":"Color denied"}`), nil
		}
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	twitchShowClip(ctx, env, "ch",
		[]map[string]any{{"id": "c1", "url": "https://clips.twitch.tv/c1", "duration": float64(12), "game_id": "g1"}},
		map[string]any{"id": "streamer-id", "login": "streamer", "display_name": "Streamer"},
		map[string]any{"title": "Title"}, false)
	for key := range redisClient.data {
		if strings.HasPrefix(key, "twitch:ch:clips:queue:data:") {
			t.Fatalf("color failure should not queue: %s", key)
		}
	}
}
