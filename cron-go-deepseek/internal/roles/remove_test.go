package roles

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func TestShouldDiscardRoleRecordForAPIError(t *testing.T) {
	discard := []string{
		"The user is not a VIP of the channel",
		"Is not VIP",
		"The user is not a moderator",
		"is not moderator",
		"does not have moderator permissions",
		"NOT A VIP 😀",
	}
	for _, message := range discard {
		if !ShouldDiscardRoleRecordForAPIError(message) {
			t.Fatalf("message %q should discard", message)
		}
	}
	for _, message := range []string{"", "Internal server error", "rate limited", "The user is not a v i p"} {
		if ShouldDiscardRoleRecordForAPIError(message) {
			t.Fatalf("message %q should retain", message)
		}
	}
}

func TestRemoveVIPUsesStreamerAuthAndDeleteQuery(t *testing.T) {
	twitch := &fakeTwitch{resp: helixResponse(204, "")}
	logger := &fakeLogger{}
	cache := newFakeCache()
	remover := NewRemover(rolesTestEnv(twitch, logger, &fakeClock{now: time.Unix(0, 0).UTC()}, nil), cache)
	result := remover.RemoveVIP(context.Background(), "chan-1", "user-😀")
	if result.Error || result.Message != "Success" || result.Status != 200 || result.Type != "" {
		t.Fatalf("result = %+v", result)
	}
	calls := twitch.recorded()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: "chan-1"}) ||
		call.method != "DELETE" || call.path != "channels/vips" || call.body != nil {
		t.Fatalf("call = %+v", call)
	}
	if call.query.Get("broadcaster_id") != "chan-1" || call.query.Get("user_id") != "user-😀" {
		t.Fatalf("query = %v", call.query)
	}
	if len(cache.operations()) != 0 {
		t.Fatalf("VIP removal should not touch cache: %+v", cache.operations())
	}
	if len(logger.records()) != 0 {
		t.Fatalf("unexpected logs: %+v", logger.records())
	}
	options := twitch.recordedOptions()
	if len(options) != 1 || !options[0].DisableRetries {
		t.Fatalf("helix options = %+v, want DisableRetries direct-fetch semantics", options)
	}
}

func TestRemoveRole401ReturnsProviderErrorWithoutRetryWrapper(t *testing.T) {
	twitch := &fakeTwitch{resp: helixResponse(401, `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`)}
	logger := &fakeLogger{}
	remover := NewRemover(rolesTestEnv(twitch, logger, nil, nil), newFakeCache())
	result := remover.RemoveVIP(context.Background(), "chan-1", "user-1")
	if !result.Error || result.Message != "Invalid OAuth token" ||
		result.Status != 401 || result.Type != "Unauthorized" {
		t.Fatalf("result = %+v", result)
	}
	calls := twitch.recorded()
	if len(calls) != 1 || calls[0].method != "DELETE" || calls[0].path != "channels/vips" {
		t.Fatalf("calls = %+v", calls)
	}
	options := twitch.recordedOptions()
	if len(options) != 1 || !options[0].DisableRetries {
		t.Fatalf("helix options = %+v, want DisableRetries", options)
	}
	if len(logger.records()) != 0 {
		t.Fatalf("direct 401 should not log retry/refresh failures: %+v", logger.records())
	}
}

func TestRemoveModerator401ReturnsProviderErrorWithoutRetryWrapper(t *testing.T) {
	twitch := &fakeTwitch{resp: helixResponse(401, `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`)}
	logger := &fakeLogger{}
	cache := newFakeCache()
	remover := NewRemover(rolesTestEnv(twitch, logger, nil, nil), cache)
	result := remover.RemoveModerator(context.Background(), "chan-ñ😀", "user-1")
	if !result.Error || result.Message != "Invalid OAuth token" ||
		result.Status != 401 || result.Type != "Unauthorized" {
		t.Fatalf("result = %+v", result)
	}
	calls := twitch.recorded()
	if len(calls) != 1 || calls[0].method != "DELETE" || calls[0].path != "moderation/moderators" ||
		calls[0].auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: "chan-ñ😀"}) {
		t.Fatalf("calls = %+v", calls)
	}
	options := twitch.recordedOptions()
	if len(options) != 1 || !options[0].DisableRetries {
		t.Fatalf("helix options = %+v, want exactly one DisableRetries request", options)
	}
	if len(cache.operations()) != 0 {
		t.Fatalf("rejected removal touched moderator cache: %+v", cache.operations())
	}
	if len(logger.records()) != 0 {
		t.Fatalf("direct 401 should not log retry/refresh failures: %+v", logger.records())
	}
}

func TestRemoveVIPProviderErrors(t *testing.T) {
	t.Run("definitive API error", func(t *testing.T) {
		twitch := &fakeTwitch{resp: helixResponse(400, `{"error":"Bad Request","status":400,"message":"The user is not a VIP of the channel"}`)}
		logger := &fakeLogger{}
		remover := NewRemover(rolesTestEnv(twitch, logger, nil, nil), newFakeCache())
		result := remover.RemoveVIP(context.Background(), "chan-1", "user-1")
		if !result.Error || result.Message != "The user is not a VIP of the channel" ||
			result.Status != 400 || result.Type != "Bad Request" {
			t.Fatalf("result = %+v", result)
		}
		if !ShouldDiscardRoleRecordForAPIError(result.Message) {
			t.Fatalf("expected discardable message")
		}
	})
	t.Run("malformed error body", func(t *testing.T) {
		twitch := &fakeTwitch{resp: helixResponse(500, "<html>oops</html>")}
		logger := &fakeLogger{}
		remover := NewRemover(rolesTestEnv(twitch, logger, nil, nil), newFakeCache())
		result := remover.RemoveVIP(context.Background(), "chan-1", "user-1")
		if !result.Error || result.Message != "Internal server error" || result.Type != "error" {
			t.Fatalf("result = %+v", result)
		}
		logs := logger.records()
		if len(logs) != 1 || logs[0].fields["function"] != "removeChannelVIP" ||
			logs[0].fields["channelID"] != "chan-1" || logs[0].fields["userID"] != "user-1" {
			t.Fatalf("logs = %+v", logs)
		}
	})
	t.Run("streamer auth failure maps to permission error", func(t *testing.T) {
		twitch := &fakeTwitch{err: &twitchclient.AuthError{
			Kind:    platform.TwitchAuthStreamer,
			Status:  403,
			Message: "[⚠️] Streamer not found for ID: chan-ñ [/⚠️]",
		}}
		logger := &fakeLogger{}
		remover := NewRemover(rolesTestEnv(twitch, logger, nil, nil), newFakeCache())
		result := remover.RemoveVIP(context.Background(), "chan-ñ", "user-1")
		if !result.Error || result.Status != 403 || result.Type != "permission_error" ||
			result.Message != "[⚠️] Streamer not found for ID: chan-ñ [/⚠️]" {
			t.Fatalf("result = %+v", result)
		}
		if len(logger.records()) != 0 {
			t.Fatalf("permission error should not log a removal failure: %+v", logger.records())
		}
	})
	t.Run("transport error logs and returns internal", func(t *testing.T) {
		twitch := &fakeTwitch{err: errors.New("socket down 😀")}
		logger := &fakeLogger{}
		remover := NewRemover(rolesTestEnv(twitch, logger, nil, nil), newFakeCache())
		result := remover.RemoveVIP(context.Background(), "chan-1", "user-1")
		if !result.Error || result.Message != "Internal server error" || result.Type != "error" {
			t.Fatalf("result = %+v", result)
		}
		logs := logger.records()
		if len(logs) != 1 || logs[0].fields["error"] != "socket down 😀" ||
			logs[0].opt.ChannelID != "chan-1" || logs[0].opt.Destination != platform.LogDestinationBoth {
			t.Fatalf("logs = %+v", logs)
		}
	})
}

func TestRemoveModeratorUpdatesCachedJSONAndSets(t *testing.T) {
	const channelID = "chan-1"
	const userID = "202"
	cache := newFakeCache()
	jsonKey, idsKey, loginsKey, mappingKey := moderatorCacheKeys(channelID)
	cached := `{"error":false,"message":"Success","data":[{"user_id":"101","user_login":"alice","user_name":"Alice"},{"user_id":"202","user_login":"Ñandú😀","user_name":"Ñandú 😀"}],"ids":["101","202"],"logins":["alice","Ñandú😀"],"displayNames":["Alice","Ñandú 😀"]}`
	cache.values[jsonKey] = cached
	cache.sets[idsKey] = map[string]bool{"101": true, "202": true}
	cache.sets[loginsKey] = map[string]bool{"alice": true, "Ñandú😀": true}
	cache.hashes[mappingKey] = map[string]string{"alice": "101", "Ñandú😀": "202"}

	twitch := &fakeTwitch{resp: helixResponse(204, "")}
	logger := &fakeLogger{}
	remover := NewRemover(rolesTestEnv(twitch, logger, nil, nil), cache)
	result := remover.RemoveModerator(context.Background(), channelID, userID)
	if result.Error || result.Message != "Moderator removed" || result.Status != 200 || result.Type != "success" {
		t.Fatalf("result = %+v", result)
	}
	stored := cache.values[jsonKey]
	if strings.Contains(stored, userID) {
		t.Fatalf("removed user still present in cached JSON: %s", stored)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(stored), &parsed); err != nil {
		t.Fatalf("cached JSON invalid: %v (%s)", err, stored)
	}
	data := parsed["data"].([]any)
	ids := parsed["ids"].([]any)
	logins := parsed["logins"].([]any)
	displayNames := parsed["displayNames"].([]any)
	if len(data) != 1 || len(ids) != 1 || len(logins) != 1 || len(displayNames) != 1 {
		t.Fatalf("cached groups = %+v", parsed)
	}
	if data[0].(map[string]any)["user_id"] != "101" || ids[0] != "101" ||
		logins[0] != "alice" || displayNames[0] != "Alice" {
		t.Fatalf("cached values = %+v", parsed)
	}
	if cache.opTTL["set:"+jsonKey] != 7200*time.Second {
		t.Fatalf("json TTL = %s, want 2h", cache.opTTL["set:"+jsonKey])
	}
	if cache.sets[idsKey]["202"] || cache.sets[loginsKey]["Ñandú😀"] {
		t.Fatalf("sets were not cleaned")
	}
	if _, exists := cache.hashes[mappingKey]["Ñandú😀"]; exists {
		t.Fatalf("mapping was not cleaned")
	}
	ops := cache.operations()
	if len(ops) != 5 || ops[0].name != "get" || ops[1].name != "set" ||
		ops[2].name != "srem" || ops[2].args[0] != "202" ||
		ops[3].name != "srem" || ops[3].args[0] != "Ñandú😀" ||
		ops[4].name != "hdel" || ops[4].args[0] != "Ñandú😀" {
		t.Fatalf("ops = %+v", ops)
	}
}

func TestRemoveModeratorUpdatesSetsWithoutCachedJSON(t *testing.T) {
	const channelID = "chan-2"
	const userID = "202"
	cache := newFakeCache()
	_, idsKey, loginsKey, mappingKey := moderatorCacheKeys(channelID)
	cache.sets[idsKey] = map[string]bool{"202": true}
	cache.sets[loginsKey] = map[string]bool{"alice": true, "Ñandú😀": true}
	cache.hashes[mappingKey] = map[string]string{"alice": "101", "Ñandú😀": "202"}
	twitch := &fakeTwitch{resp: helixResponse(204, "")}
	remover := NewRemover(rolesTestEnv(twitch, &fakeLogger{}, nil, nil), cache)
	result := remover.RemoveModerator(context.Background(), channelID, userID)
	if result.Error {
		t.Fatalf("result = %+v", result)
	}
	ops := cache.operations()
	names := make([]string, len(ops))
	for index, op := range ops {
		names[index] = op.name
	}
	want := []string{"get", "srem", "smembers", "hgetall", "srem", "hdel"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("ops = %v, want %v", names, want)
	}
	if cache.sets[idsKey]["202"] || cache.sets[loginsKey]["Ñandú😀"] || cache.hashes[mappingKey]["Ñandú😀"] != "" {
		t.Fatalf("cache was not cleaned: %+v %+v %+v", cache.sets, cache.hashes, cache.values)
	}
}

func TestRemoveModeratorCachedJSONWithUnknownUserIsNoop(t *testing.T) {
	cache := newFakeCache()
	jsonKey, _, _, _ := moderatorCacheKeys("chan-3")
	cache.values[jsonKey] = `{"data":[{"user_id":"101","user_login":"alice"}],"ids":["101"],"logins":["alice"],"displayNames":["Alice"]}`
	remover := NewRemover(rolesTestEnv(&fakeTwitch{resp: helixResponse(204, "")}, &fakeLogger{}, nil, nil), cache)
	result := remover.RemoveModerator(context.Background(), "chan-3", "999")
	if result.Error {
		t.Fatalf("result = %+v", result)
	}
	ops := cache.operations()
	if len(ops) != 1 || ops[0].name != "get" {
		t.Fatalf("ops = %+v", ops)
	}
}

func TestRemoveModeratorCacheAndProviderErrors(t *testing.T) {
	t.Run("cache read error is internal", func(t *testing.T) {
		cache := newFakeCache()
		cache.getErr = errors.New("redis down 😀")
		logger := &fakeLogger{}
		remover := NewRemover(rolesTestEnv(&fakeTwitch{resp: helixResponse(204, "")}, logger, nil, nil), cache)
		result := remover.RemoveModerator(context.Background(), "chan-1", "202")
		if !result.Error || result.Message != "Internal server error" || result.Type != "error" {
			t.Fatalf("result = %+v", result)
		}
		logs := logger.records()
		if len(logs) != 1 || logs[0].fields["function"] != "removeChannelModerator" ||
			logs[0].fields["error"] != "redis down 😀" {
			t.Fatalf("logs = %+v", logs)
		}
	})
	t.Run("malformed cached JSON is internal", func(t *testing.T) {
		cache := newFakeCache()
		jsonKey, _, _, _ := moderatorCacheKeys("chan-1")
		cache.values[jsonKey] = "{not-json"
		logger := &fakeLogger{}
		remover := NewRemover(rolesTestEnv(&fakeTwitch{resp: helixResponse(204, "")}, logger, nil, nil), cache)
		result := remover.RemoveModerator(context.Background(), "chan-1", "202")
		if !result.Error || result.Message != "Internal server error" {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("api error keeps response fields", func(t *testing.T) {
		twitch := &fakeTwitch{resp: helixResponse(404, `{"error":"Not Found","status":404,"message":"The user does not have moderator permissions"}`)}
		remover := NewRemover(rolesTestEnv(twitch, &fakeLogger{}, nil, nil), newFakeCache())
		result := remover.RemoveModerator(context.Background(), "chan-1", "202")
		if !result.Error || result.Status != 404 || result.Type != "Not Found" ||
			result.Message != "The user does not have moderator permissions" {
			t.Fatalf("result = %+v", result)
		}
	})
}
