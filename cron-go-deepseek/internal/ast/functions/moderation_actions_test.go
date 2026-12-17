package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func TestChannelAndChatActionsProviderErrors(t *testing.T) {
	ctx := context.Background()
	clock := newModerationTestClock(1_700_000_000_000)
	redisFake := newModerationTestRedis()

	// Streamer auth failures preserve the permission_error result shape.
	twitch := &moderationTestTwitch{respond: func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitchint.AuthError{Kind: platform.TwitchAuthStreamer, Status: 403, Message: "streamer reauth"}
	}}
	authEnv := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	result := moderationAddChannelVIP(ctx, authEnv, "chan", "u1")
	if !result.Error || result.Status != 403 || result.Message != "streamer reauth" || result.Type != "permission_error" {
		t.Fatalf("add vip auth failure = %+v", result)
	}
	removeResult := moderationRemoveChannelVIP(ctx, authEnv, "chan", "u1")
	if !removeResult.Error || removeResult.Status != 403 || removeResult.Message != "streamer reauth" || removeResult.Type != "permission_error" {
		t.Fatalf("remove vip auth failure = %+v", removeResult)
	}
	addMod := moderationAddModerator(ctx, authEnv, "chan", "u1")
	if addMod.Status != 403 || addMod.Message != "streamer reauth" || addMod.Error != "permission_error" {
		t.Fatalf("add moderator auth failure = %+v", addMod)
	}
	removeMod := moderationRemoveChannelModerator(ctx, authEnv, "chan", "u1")
	if !removeMod.Error || removeMod.Status != 403 || removeMod.Message != "streamer reauth" || removeMod.Type != "permission_error" {
		t.Fatalf("remove moderator auth failure = %+v", removeMod)
	}

	transport := &moderationTestTwitch{respond: func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, errors.New("network down")
	}}
	transportEnv := moderationTestEnv(transport, &moderationTestCache{client: redisFake}, clock)
	result = moderationAddChannelVIP(ctx, transportEnv, "chan", "u1")
	if !result.Error || result.Message != "Internal server error" || result.Type != "error" || result.Status != 0 {
		t.Fatalf("add vip transport = %+v", result)
	}
	result = moderationRemoveChannelVIP(ctx, transportEnv, "chan", "u1")
	if !result.Error || result.Message != "Internal server error" || result.Type != "error" {
		t.Fatalf("remove vip transport = %+v", result)
	}
	clear := moderationClearChat(ctx, transportEnv, "chan")
	if !clear.Error || clear.Message != "Internal server error" || clear.Status != 500 || clear.Type != "error" {
		t.Fatalf("clear chat transport = %+v", clear)
	}

	// Non-204 responses expose Twitch message/status/type.
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch call.path {
		case "channels/vips":
			return moderationTestResponse(400, `{"error":"Bad Request","status":400,"message":"vip failed"}`), nil
		case "moderation/moderators":
			if call.method == http.MethodPost {
				return moderationTestResponse(500, `{"error":"Internal","status":500,"message":""}`), nil
			}
			return moderationTestResponse(403, `{"error":"Forbidden","status":403,"message":"remove failed"}`), nil
		case "moderation/chat":
			return moderationTestResponse(400, `{"error":"Bad Request","message":"chat failed"}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	result = moderationAddChannelVIP(ctx, authEnv, "chan", "u1")
	if !result.Error || result.Message != "vip failed" || result.Status != 400 || result.Type != "Bad Request" {
		t.Fatalf("add vip provider error = %+v", result)
	}
	result = moderationRemoveChannelVIP(ctx, authEnv, "chan", "u1")
	if !result.Error || result.Message != "vip failed" || result.Status != 400 {
		t.Fatalf("remove vip provider error = %+v", result)
	}
	addMod = moderationAddModerator(ctx, authEnv, "chan", "u1")
	if addMod.Status != 500 || addMod.Message != "Failed to add moderator" || addMod.Error != "Internal" || addMod.Type != "error" {
		t.Fatalf("add moderator provider error = %+v", addMod)
	}
	removeMod = moderationRemoveChannelModerator(ctx, authEnv, "chan", "u1")
	if !removeMod.Error || removeMod.Message != "remove failed" || removeMod.Status != 403 || removeMod.Type != "Forbidden" {
		t.Fatalf("remove moderator provider error = %+v", removeMod)
	}
	clear = moderationClearChat(ctx, authEnv, "chan")
	if !clear.Error || clear.Message != "chat failed" || clear.Status != 400 {
		t.Fatalf("clear chat provider error = %+v", clear)
	}

	// Success paths and request contracts.
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch call.path {
		case "channels/vips":
			return moderationTestResponse(204, ``), nil
		case "moderation/chat":
			return moderationTestResponse(204, ``), nil
		case "chat/settings":
			if call.method == http.MethodGet {
				return moderationTestResponse(200, `{"data":[{"emote_mode":false}]}`), nil
			}
			return moderationTestResponse(200, `{"data":[{"emote_mode":true}]}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	result = moderationAddChannelVIP(ctx, authEnv, "chan", "u1")
	if result.Error || result.Status != 200 || result.Message != "Success" {
		t.Fatalf("add vip success = %+v", result)
	}
	result = moderationRemoveChannelVIP(ctx, authEnv, "chan", "u1")
	if result.Error || result.Status != 200 || result.Message != "Success" {
		t.Fatalf("remove vip success = %+v", result)
	}
	clear = moderationClearChat(ctx, authEnv, "chan")
	if clear.Error || clear.Status != 200 || clear.Message != "Chat cleared" {
		t.Fatalf("clear chat success = %+v", clear)
	}
	only := moderationGetOnlyEmotes(ctx, authEnv, "chan")
	if only.Error || only.Status != 200 || only.Data {
		t.Fatalf("get only emotes success = %+v", only)
	}
	set := moderationSetOnlyEmotes(ctx, authEnv, "chan", true)
	if set.Error || set.Status != 200 || set.Message != "Success" || set.Data["emote_mode"] != true {
		t.Fatalf("set only emotes success = %+v", set)
	}
	calls := authEnv.Twitch.(*moderationTestTwitch).recorded()
	var setCall moderationTestHelixCall
	for _, call := range calls {
		if call.path == "chat/settings" && call.method == http.MethodPatch {
			setCall = call
		}
	}
	if setCall.path == "" || setCall.query.Get("broadcaster_id") != "chan" || setCall.query.Get("moderator_id") != moderationBotAccountID {
		t.Fatalf("set only emotes call = %+v", setCall)
	}
	setBody := moderationTestJSONBody(t, setCall.body)
	if setBody["emote_mode"] != true {
		t.Fatalf("set only emotes body = %#v", setBody)
	}
	// Invalid response bodies become internal errors.
	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, `not json`), nil
	}
	if only = moderationGetOnlyEmotes(ctx, authEnv, "chan"); !only.Error || only.Message != "Internal server error" || only.Status != 500 {
		t.Fatalf("get only emotes invalid json = %+v", only)
	}
	if set = moderationSetOnlyEmotes(ctx, authEnv, "chan", false); !set.Error || set.Message != "Internal server error" || set.Status != 500 {
		t.Fatalf("set only emotes invalid json = %+v", set)
	}
	if clear = moderationClearChat(ctx, authEnv, "chan"); !clear.Error || clear.Message != "Internal server error" || clear.Status != 500 {
		t.Fatalf("clear chat invalid json = %+v", clear)
	}
}

func TestModeratorCacheUpdatesAndLookup(t *testing.T) {
	ctx := context.Background()
	redisFake := newModerationTestRedis()
	clock := newModerationTestClock(1_700_000_000_000)
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.method == http.MethodPost && call.path == "moderation/moderators":
			return moderationTestResponse(204, ``), nil
		case call.method == http.MethodDelete && call.path == "moderation/moderators":
			return moderationTestResponse(204, ``), nil
		case call.method == http.MethodGet && call.path == "users" && call.query.Get("id") == "u1":
			return moderationTestResponse(200, `{"data":[{"id":"u1","login":"alice","display_name":"Alice"}]}`), nil
		case call.method == http.MethodGet && call.path == "moderation/moderators":
			return moderationTestResponse(200, `{"data":[{"user_id":"u1","user_login":"alice","user_name":"Alice"},{"user_id":"u2","user_login":"bob","user_name":"Bob"}]}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	jsonKey, idsKey, loginsKey, mappingKey := moderationModeratorsKeys("chan")
	redisFake.values[jsonKey] = `{"error":false,"message":"Success","data":[],"ids":[],"logins":[],"displayNames":[]}`
	result := moderationAddModerator(ctx, env, "chan", "u1")
	if result.Status != 200 || result.Message != "Success" {
		t.Fatalf("addModerator cache add = %+v", result)
	}
	var cached moderationModeratorsCache
	if err := json.Unmarshal([]byte(redisFake.values[jsonKey]), &cached); err != nil {
		t.Fatalf("unmarshal moderator cache: %v", err)
	}
	if len(cached.Data) != 1 || cached.Data[0].UserID != "u1" || cached.Data[0].UserLogin != "alice" ||
		cached.Data[0].UserName != "Alice" || len(cached.IDs) != 1 || cached.IDs[0] != "u1" {
		t.Fatalf("moderator cache after add = %+v", cached)
	}
	if redisFake.ttls[jsonKey] != 7200*time.Second || redisFake.ttls[idsKey] != 7200*time.Second ||
		redisFake.ttls[loginsKey] != 7200*time.Second || redisFake.ttls[mappingKey] != 7200*time.Second {
		t.Fatalf("moderator cache ttl = %v %v %v %v", redisFake.ttls[jsonKey], redisFake.ttls[idsKey], redisFake.ttls[loginsKey], redisFake.ttls[mappingKey])
	}
	if _, ok := redisFake.sets[idsKey]["u1"]; !ok {
		t.Fatalf("moderator ids set = %#v", redisFake.sets[idsKey])
	}
	if _, ok := redisFake.sets[loginsKey]["alice"]; !ok {
		t.Fatalf("moderator logins set = %#v", redisFake.sets[loginsKey])
	}
	if redisFake.hashes[mappingKey]["alice"] != "u1" {
		t.Fatalf("moderator mapping = %#v", redisFake.hashes[mappingKey])
	}
	removed := moderationRemoveChannelModerator(ctx, env, "chan", "u1")
	if removed.Error || removed.Message != "Moderator removed" || removed.Status != 200 || removed.Type != "success" {
		t.Fatalf("remove moderator cache = %+v", removed)
	}
	if err := json.Unmarshal([]byte(redisFake.values[jsonKey]), &cached); err != nil {
		t.Fatalf("unmarshal removed cache: %v", err)
	}
	if len(cached.Data) != 0 || len(cached.IDs) != 0 || len(cached.Logins) != 0 || len(cached.DisplayNames) != 0 {
		t.Fatalf("moderator cache after remove = %+v", cached)
	}
	// Removal without cached JSON falls back to the sets/hash mapping.
	redisFake.sets[idsKey] = map[string]struct{}{"u2": {}}
	redisFake.sets[loginsKey] = map[string]struct{}{"bob": {}}
	redisFake.hashes[mappingKey] = map[string]string{"bob": "u2"}
	delete(redisFake.values, jsonKey)
	removed = moderationRemoveChannelModerator(ctx, env, "chan", "u2")
	if removed.Error {
		t.Fatalf("remove moderator fallback = %+v", removed)
	}
	if _, ok := redisFake.hashes[mappingKey]["bob"]; ok {
		t.Fatalf("fallback mapping not removed: %#v", redisFake.hashes[mappingKey])
	}
	if _, ok := redisFake.sets[loginsKey]["bob"]; ok {
		t.Fatalf("fallback login not removed: %#v", redisFake.sets[loginsKey])
	}
	if _, ok := redisFake.sets[idsKey]; ok {
		t.Fatalf("fallback ids key remains: %#v", redisFake.sets[idsKey])
	}

	// Cached moderator list update preserves all fields.
	redisFake.values[jsonKey] = `{"error":false,"message":"Success","data":[{"user_id":"u2","user_login":"bob","user_name":"Bob"}],"ids":["u2"],"logins":["bob"],"displayNames":["Bob"]}`
	redisFake.sets[idsKey] = map[string]struct{}{"u2": {}}
	redisFake.sets[loginsKey] = map[string]struct{}{"bob": {}}
	redisFake.hashes[mappingKey] = map[string]string{"bob": "u2"}
	removed = moderationRemoveChannelModerator(ctx, env, "chan", "u2")
	if removed.Error {
		t.Fatalf("remove moderator cached u2 = %+v", removed)
	}
	if err := json.Unmarshal([]byte(redisFake.values[jsonKey]), &cached); err != nil {
		t.Fatalf("unmarshal u2 cache: %v", err)
	}
	if len(cached.Data) != 0 || cached.Error || cached.Message != "Success" {
		t.Fatalf("u2 removed cache = %+v", cached)
	}

	// getChannelModerators fresh fetch caches ids/logins/mapping and role checks
	// read membership/emptiness from cache without another Twitch call.
	redisFake = newModerationTestRedis()
	env = moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	list := moderationGetChannelModerators(ctx, env, "chan", nil, true)
	if list.Error || len(list.Data) != 2 || len(list.IDs) != 2 || list.IDs[0] != "u1" || list.Logins[1] != "bob" ||
		list.DisplayNames[0] != "Alice" {
		t.Fatalf("getChannelModerators = %+v", list)
	}
	if _, ok := redisFake.sets[idsKey]["u1"]; !ok {
		t.Fatalf("fetched ids cache = %#v", redisFake.sets[idsKey])
	}
	if redisFake.hashes[mappingKey]["alice"] != "u1" || redisFake.hashes[mappingKey]["bob"] != "u2" {
		t.Fatalf("fetched mapping = %#v", redisFake.hashes[mappingKey])
	}
	before := len(twitch.recorded())
	status := moderationIsTwitchModeratorByID(ctx, env, "chan", "u2")
	if status.Error || !status.IsModerator || status.Message != "User is a moderator" {
		t.Fatalf("moderator id check = %+v", status)
	}
	if len(twitch.recorded()) != before {
		t.Fatal("cached moderator id check called Twitch")
	}
	status = moderationIsTwitchModeratorByID(ctx, env, "chan", "unknown")
	if status.Error || status.IsModerator || status.Message != "User is not a moderator" {
		t.Fatalf("non moderator id check = %+v", status)
	}
	if len(twitch.recorded()) != before {
		t.Fatal("cached non-moderator check called Twitch")
	}
	// skip_cache bypasses the ids set; with the cached list removed it must fetch.
	delete(redisFake.values, jsonKey)
	status = moderationIsTwitchModeratorByID(ctx, env, "chan", "unknown", true)
	if status.Error || status.IsModerator {
		t.Fatalf("skip cache moderator check = %+v", status)
	}
	if len(twitch.recorded()) == before {
		t.Fatal("skip cache moderator check did not call Twitch")
	}
	// Cache errors map to Internal server error.
	redisFake.sismemberErr = errors.New("cache down")
	status = moderationIsTwitchModeratorByID(ctx, env, "chan", "u2")
	if !status.Error || status.Message != "Internal server error" || status.IsModerator {
		t.Fatalf("moderator cache error = %+v", status)
	}
	redisFake.sismemberErr = nil
	redisFake.values[jsonKey] = `{"data":` // corrupt JSON
	redisFake.sets[idsKey] = nil
	delete(redisFake.sets, idsKey)
	status = moderationIsTwitchModeratorByID(ctx, env, "chan", "u2")
	if !status.Error || status.Message != "Internal server error" {
		t.Fatalf("corrupt cache moderator check = %+v", status)
	}
}

func TestUserLookupAndSendChatProviderErrors(t *testing.T) {
	ctx := context.Background()
	clock := newModerationTestClock(1_700_000_000_000)
	redisFake := newModerationTestRedis()
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.path == "users" && call.query.Get("login") == "alice":
			return moderationTestResponse(200, `{"data":[{"id":"u1","login":"alice","display_name":"Álvarez😀"}]}`), nil
		case call.path == "users" && call.query.Get("login") == "empty":
			return moderationTestResponse(200, `{"data":[]}`), nil
		case call.path == "users" && call.query.Get("login") == "badjson":
			return moderationTestResponse(200, `not json`), nil
		case call.path == "users" && call.query.Get("login") == "err":
			return moderationTestResponse(401, `{"error":"Unauthorized","status":401,"message":"bad token"}`), nil
		case call.path == "chat/messages":
			return moderationTestResponse(200, `{"data":[{"message_id":"msg1","is_sent":true}]}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	user := moderationGetUserByLogin(ctx, env, "alice")
	if user.Error || user.Data == nil || user.Data.ID != "u1" || user.Data.Login != "alice" || user.Data.DisplayName != "Álvarez😀" {
		t.Fatalf("user lookup multibyte = %+v", user)
	}
	lookupCall := twitch.recorded()[len(twitch.recorded())-1]
	if lookupCall.auth.Kind != platform.TwitchAuthApp || lookupCall.method != http.MethodGet || lookupCall.path != "users" {
		t.Fatalf("user lookup call = %+v", lookupCall)
	}
	user = moderationGetUserByLogin(ctx, env, "empty")
	if !user.Error || user.Message != "User not found" || user.Data != nil {
		t.Fatalf("user lookup empty = %+v", user)
	}
	user = moderationGetUserByLogin(ctx, env, "badjson")
	if !user.Error || user.Message != "Internal server error" {
		t.Fatalf("user lookup bad json = %+v", user)
	}
	user = moderationGetUserByLogin(ctx, env, "err")
	if !user.Error || user.Message != "bad token" || user.Status != 401 {
		t.Fatalf("user lookup provider error = %+v", user)
	}
	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, errors.New("network down")
	}
	user = moderationGetUserByLogin(ctx, env, "alice")
	if !user.Error || user.Message != "Internal server error" {
		t.Fatalf("user lookup transport error = %+v", user)
	}

	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, `{"data":[{"message_id":"msg1","is_sent":true}]}`), nil
	}
	sent := moderationSendTwitchChatMessage(ctx, env, "chan", "hola ñandú 😀")
	if sent.Error || sent.Status != 200 || sent.Type != "success" || sent.Data == nil || sent.Data.MessageID != "msg1" {
		t.Fatalf("send chat success = %+v", sent)
	}
	sendCall := twitch.recorded()[len(twitch.recorded())-1]
	if sendCall.auth.Kind != platform.TwitchAuthApp || sendCall.method != http.MethodPost || sendCall.path != "chat/messages" ||
		sendCall.query != nil {
		t.Fatalf("send chat call = %+v", sendCall)
	}
	sendBody := moderationTestJSONBody(t, sendCall.body)
	if sendBody["broadcaster_id"] != "chan" || sendBody["sender_id"] != moderationBotAccountID ||
		sendBody["message"] != "hola ñandú 😀" || sendBody["for_source_only"] != true {
		t.Fatalf("send chat body = %#v", sendBody)
	}
	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, `{"data":[{"message_id":"msg2","is_sent":false,"drop_reason":{"message":"held"}}]}`), nil
	}
	sent = moderationSendTwitchChatMessage(ctx, env, "chan", "held message")
	if !sent.Error || sent.Message != "Message held for moderation review by Twitch" || sent.Type != "held_for_moderation" {
		t.Fatalf("send chat held = %+v", sent)
	}
	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(500, `{"error":"Internal","message":"send failed"}`), nil
	}
	sent = moderationSendTwitchChatMessage(ctx, env, "chan", "bad")
	if !sent.Error || sent.Message != "send failed" || sent.Status != 500 || sent.Type != "Internal" {
		t.Fatalf("send chat provider error = %+v", sent)
	}
	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(500, `{"error":"Internal"}`), nil
	}
	sent = moderationSendTwitchChatMessage(ctx, env, "chan", "bad")
	if !sent.Error || sent.Message != "undefined" || sent.Status != 500 {
		t.Fatalf("send chat missing message = %+v", sent)
	}
	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, errors.New("network down")
	}
	sent = moderationSendTwitchChatMessage(ctx, env, "chan", "bad")
	if !sent.Error || sent.Message != "Error sending Twitch chat message" || sent.Status != 500 {
		t.Fatalf("send chat transport = %+v", sent)
	}
	twitch.respond = func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitchint.AuthError{Kind: platform.TwitchAuthApp, Status: 500, Message: "Failed to get Twitch app token"}
	}
	sent = moderationSendTwitchChatMessage(ctx, env, "chan", "bad")
	if !sent.Error || sent.Message != "Failed to get Twitch app token" || sent.Status != 500 {
		t.Fatalf("send chat auth = %+v", sent)
	}
}

func TestPrimaryModerationHandlersErrorsAndVIPModFlows(t *testing.T) {
	ctx := context.Background()
	clock := newModerationTestClock(1_700_000_000_000)
	redisFake := newModerationTestRedis()
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.method == http.MethodGet && call.path == "users" && call.query.Get("login") != "":
			login := call.query.Get("login")
			if login == "missing" {
				return moderationTestResponse(200, `{"data":[]}`), nil
			}
			return moderationTestResponse(200, fmt.Sprintf(`{"data":[{"id":"u-%s","login":"%s","display_name":"%s"}]}`, login, login, login)), nil
		case call.method == http.MethodGet && call.path == "users" && call.query.Get("id") != "":
			return moderationTestResponse(200, `{"data":[]}`), nil
		case call.method == http.MethodPost && call.path == "channels/vips":
			return moderationTestResponse(204, ``), nil
		case call.method == http.MethodDelete && call.path == "channels/vips":
			return moderationTestResponse(204, ``), nil
		case call.method == http.MethodPost && call.path == "moderation/moderators":
			return moderationTestResponse(204, ``), nil
		case call.method == http.MethodDelete && call.path == "moderation/moderators":
			return moderationTestResponse(204, ``), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	freeCtx := moderationTestContext(8)
	freeCtx.UserPlan = ast.PlanFree
	call := &ast.Call{Env: env, Context: freeCtx}
	value, err := vipHandler(ctx, call, []ast.Value{"GoodUser", "7"})
	if err != nil || value != "" {
		t.Fatalf("vip free plan = %#v, %v", value, err)
	}
	calls := twitch.recorded()
	if calls[len(calls)-1].path != "channels/vips" || calls[len(calls)-1].auth.Kind != platform.TwitchAuthStreamer {
		t.Fatalf("vip helix call = %+v", calls[len(calls)-1])
	}
	// Invalid days on a paid plan is reported after VIP succeeds.
	paidCtx := moderationTestContext(8)
	paidCtx.UserPlan = ast.PlanPro
	value, err = vipHandler(ctx, &ast.Call{Env: env, Context: paidCtx}, []ast.Value{"gooduser", "366"})
	if err != nil || value != "Invalid days value. Days must be between 1 and 365." {
		t.Fatalf("vip invalid days = %#v, %v", value, err)
	}
	if _, err = vipHandler(ctx, &ast.Call{Env: env, Context: paidCtx}, []ast.Value{"gooduser", "7"}); err == nil {
		t.Fatal("vip paid days without Mongo should fail")
	}
	value, err = vipHandler(ctx, call, []ast.Value{"missing"})
	if err != nil || value != "User not found" {
		t.Fatalf("vip user missing = %#v, %v", value, err)
	}
	value, err = vipHandler(ctx, call, []ast.Value{"@@"})
	if err != nil || value != "Usage: $(add.vip user [days])" {
		t.Fatalf("vip usage = %#v, %v", value, err)
	}
	value, err = unvipHandler(ctx, call, []ast.Value{"GoodUser"})
	if err != nil || value != "" {
		t.Fatalf("unvip success = %#v, %v", value, err)
	}
	value, err = unvipHandler(ctx, call, []ast.Value{"missing"})
	if err != nil || value != "" {
		t.Fatalf("unvip lookup failure = %#v, %v", value, err)
	}
	// add.mod on free plan skips temporary role persistence; paid persists.
	value, err = modHandler(ctx, call, []ast.Value{"GoodUser", "30"})
	if err != nil || value != "" {
		t.Fatalf("mod free plan = %#v, %v", value, err)
	}
	if _, err = modHandler(ctx, &ast.Call{Env: env, Context: paidCtx}, []ast.Value{"gooduser", "30"}); err == nil {
		t.Fatal("mod paid days without Mongo should fail")
	}
	value, err = modHandler(ctx, call, []ast.Value{"missing"})
	if err != nil || value != "User not found" {
		t.Fatalf("mod user missing = %#v, %v", value, err)
	}
	value, err = modHandler(ctx, call, []ast.Value{"@"})
	if err != nil || value != "Usage: $(add.mod user [days])" {
		t.Fatalf("mod usage = %#v, %v", value, err)
	}
	value, err = unmodHandler(ctx, call, []ast.Value{"GoodUser"})
	if err != nil || value != "" {
		t.Fatalf("unmod success = %#v, %v", value, err)
	}
	value, err = unmodHandler(ctx, call, []ast.Value{"missing"})
	if err != nil || value != "" {
		t.Fatalf("unmod lookup failure = %#v, %v", value, err)
	}
	// clear.chat and emoteonly toggle behavior with delayed disable.
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.path == "moderation/chat" && call.method == http.MethodDelete:
			return moderationTestResponse(204, ``), nil
		case call.path == "chat/settings" && call.method == http.MethodGet:
			return moderationTestResponse(200, `{"data":[{"emote_mode":false}]}`), nil
		case call.path == "chat/settings" && call.method == http.MethodPatch:
			return moderationTestResponse(200, `{"data":[{"emote_mode":true}]}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	value, err = clearChatHandler(ctx, call, nil)
	if err != nil || value != "" {
		t.Fatalf("clear chat handler = %#v, %v", value, err)
	}
	value, err = emoteonlyHandler(ctx, call, nil)
	if err != nil || value != "" {
		t.Fatalf("emoteonly handler = %#v, %v", value, err)
	}
	value, err = emoteonlyHandler(ctx, call, []ast.Value{"abc"})
	if err != nil || value != "" {
		t.Fatalf("emoteonly invalid duration ignored = %#v, %v", value, err)
	}
	// Provider error on clear returns its message.
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.path == "moderation/chat" {
			return moderationTestResponse(400, `{"error":"Bad","message":"cannot clear"}`), nil
		}
		return moderationTestResponse(200, `{"data":[{"emote_mode":true}]}`), nil
	}
	value, err = clearChatHandler(ctx, call, nil)
	if err != nil || value != "cannot clear" {
		t.Fatalf("clear chat provider error = %#v, %v", value, err)
	}
	value, err = emoteonlyHandler(ctx, call, nil)
	if err != nil || value != "" {
		t.Fatalf("emoteonly set failure silent = %#v, %v", value, err)
	}
}

func TestPermitAndModerationProviderHeaderErrors(t *testing.T) {
	ctx := context.Background()
	clock := newModerationTestClock(1_700_000_000_000)
	twitch := &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitchint.AuthError{Kind: platform.TwitchAuthBot, Status: 403, Message: "Bot's account does not have the permissions required"}
	}}
	env := moderationTestEnv(twitch, &moderationTestCache{client: newModerationTestRedis()}, clock)
	banResult := moderationBan(ctx, env, "chan", "u1", moderationBotAccountID, nil, "")
	if !banResult.Error || banResult.Status != 403 || banResult.Type != "permission_error" || banResult.Message == "" {
		t.Fatalf("ban bot auth error = %+v", banResult)
	}
	warnResult := moderationWarnUser(ctx, env, "chan", "u1", "reason")
	if !warnResult.Error || warnResult.Status != 403 || warnResult.Type != "permission_error" {
		t.Fatalf("warn bot auth error = %+v", warnResult)
	}
	banResult = moderationBan(ctx, moderationTestEnv(&moderationTestTwitch{respond: func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, errors.New("timeout")
	}}, &moderationTestCache{client: newModerationTestRedis()}, clock), "chan", "u1", moderationBotAccountID, nil, "")
	if !banResult.Error || banResult.Message != "Internal server error" || banResult.Type != "error" {
		t.Fatalf("ban transport error = %+v", banResult)
	}
	// Retry-After HTTP date parsing.
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	header := http.Header{}
	header.Set("Retry-After", "Fri, 02 Jan 2026 03:04:15 GMT")
	remaining, reset, retry := moderationBanRateLimitHeaders(header, now.UnixMilli())
	if remaining != nil || reset != nil || retry == nil || *retry != 10000 {
		t.Fatalf("retry date headers = %v %v %v", remaining, reset, retry)
	}
	header = http.Header{}
	header.Set("Ratelimit-Remaining", "bad")
	header.Set("Ratelimit-Reset", "-1")
	remaining, reset, retry = moderationBanRateLimitHeaders(header, now.UnixMilli())
	if remaining != nil || reset != nil || retry != nil {
		t.Fatalf("invalid rate headers = %v %v %v", remaining, reset, retry)
	}
	// Warn success with invalid/empty response body on 200 is still Warning issued.
	twitchOK := &moderationTestTwitch{respond: func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, ``), nil
	}}
	warnResult = moderationWarnUser(ctx, moderationTestEnv(twitchOK, &moderationTestCache{client: newModerationTestRedis()}, clock), "chan", "u1", strings.Repeat("ñ", 600))
	if warnResult.Error || warnResult.Message != "Warning issued" || warnResult.Status != 200 {
		t.Fatalf("warn empty 200 = %+v", warnResult)
	}
	warnBody := moderationTestJSONBody(t, twitchOK.recorded()[0].body)
	warnData, _ := warnBody["data"].(map[string]any)
	if RuneLength(warnData["reason"].(string)) != 500 {
		t.Fatalf("warn truncation runes = %d", RuneLength(warnData["reason"].(string)))
	}
}
