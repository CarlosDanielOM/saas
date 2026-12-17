package twitch

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestRemoveChannelVIP(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("5", "streamer-token", "r", time.Hour)
	h.http.handler = func(n int, req recordedRequest) (*http.Response, error) {
		if req.Method != http.MethodDelete || req.URL != HelixBaseURL+"/channels/vips?broadcaster_id=5&user_id=77" {
			t.Errorf("request %+v", req)
		}
		if n == 1 {
			return jsonResponse(204, ""), nil
		}
		return jsonResponse(422, `{"error":"Unprocessable Entity","status":422,"message":"user is not a VIP"}`), nil
	}
	if got := h.c.RemoveChannelVIP(context.Background(), "5", "77"); !reflect.DeepEqual(got, RoleResult{Message: "Success", Status: 200}) {
		t.Fatalf("success %+v", got)
	}
	want := RoleResult{Error: true, Message: "user is not a VIP", Status: 422, Type: "Unprocessable Entity"}
	if got := h.c.RemoveChannelVIP(context.Background(), "5", "77"); !reflect.DeepEqual(got, want) {
		t.Fatalf("failure %+v", got)
	}
	missing := newHarness(t)
	if got := missing.c.RemoveChannelVIP(context.Background(), "5", "77"); got.Status != 403 || got.Type != "permission_error" {
		t.Fatalf("permission %+v", got)
	}
}

func TestRemoveChannelModeratorUpdatesCachedLists(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.addStreamer("5", "streamer-token", "r", time.Hour)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) { return jsonResponse(204, ""), nil }
	key := "twitch:5:moderators"
	h.kv.setStr(key, `{"data":[{"user_id":"1","user_login":"ana"},{"user_id":"2","user_login":"josé_🐻"}],`+
		`"ids":["1","2"],"logins":["ana","josé_🐻"],"displayNames":["Ana","José 🐻"],"total":2}`)
	_ = h.kv.SAdd(ctx, key+":ids", "1", "2")
	_ = h.kv.SAdd(ctx, key+":logins", "ana", "josé_🐻")
	_ = h.kv.HSet(ctx, key+":mapping", "ana", "1", "josé_🐻", "2")

	got := h.c.RemoveChannelModerator(ctx, "5", "2")
	if !reflect.DeepEqual(got, RoleResult{Message: "Moderator removed", Status: 200, Type: "success"}) {
		t.Fatalf("result %+v", got)
	}
	raw, _ := h.kv.str(key)
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc["data"].([]any)) != 1 || !reflect.DeepEqual(doc["ids"], []any{"1"}) || !reflect.DeepEqual(doc["logins"], []any{"ana"}) ||
		!reflect.DeepEqual(doc["displayNames"], []any{"Ana"}) || doc["total"] != 2.0 || h.kv.ttl[key] != 7200*time.Second {
		t.Fatalf("cached json %s", raw)
	}
	if ids, _ := h.kv.SMembers(ctx, key+":ids"); !reflect.DeepEqual(ids, []string{"1"}) {
		t.Fatalf("ids %v", ids)
	}
	if logins, _ := h.kv.SMembers(ctx, key+":logins"); !reflect.DeepEqual(logins, []string{"ana"}) {
		t.Fatalf("logins %v", logins)
	}
	if mapping := h.kv.hash(key + ":mapping"); !reflect.DeepEqual(mapping, map[string]string{"ana": "1"}) {
		t.Fatalf("mapping %v", mapping)
	}
}

func TestRemoveChannelModeratorKeepsIDsWhenUserMissingFromIDs(t *testing.T) {
	updated, login, found, err := removeCachedModerator(`{"data":[{"user_id":"9","user_login":"x"}],"ids":["1","2"]}`, "9")
	if err != nil || !found || login != "x" {
		t.Fatalf("found %v login %q err %v", found, login, err)
	}
	var doc struct{ IDs []string }
	_ = json.Unmarshal([]byte(updated), &doc)
	if !reflect.DeepEqual(doc.IDs, []string{"1", "2"}) {
		t.Fatalf("ids %v (TypeScript splice(-1) would drop the last one)", doc.IDs)
	}
	if _, _, found, err := removeCachedModerator(`{"data":[],"ids":[]}`, "9"); found || err != nil {
		t.Fatal("absent user leaves the cache alone")
	}
}

func TestRemoveChannelModeratorWithoutJSONCache(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.addStreamer("5", "streamer-token", "r", time.Hour)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) { return jsonResponse(204, ""), nil }
	key := "twitch:5:moderators"
	_ = h.kv.SAdd(ctx, key+":ids", "2")
	_ = h.kv.SAdd(ctx, key+":logins", "bob")
	_ = h.kv.HSet(ctx, key+":mapping", "bob", "2", "ann", "3")
	if got := h.c.RemoveChannelModerator(ctx, "5", "2"); got.Error {
		t.Fatalf("result %+v", got)
	}
	if mapping := h.kv.hash(key + ":mapping"); !reflect.DeepEqual(mapping, map[string]string{"ann": "3"}) {
		t.Fatalf("mapping %v", mapping)
	}
	if ids, _ := h.kv.SMembers(ctx, key+":ids"); len(ids) != 0 {
		t.Fatalf("ids %v", ids)
	}
}

func TestRemoveChannelModeratorBadCacheIsInternalError(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("5", "streamer-token", "r", time.Hour)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) { return jsonResponse(204, ""), nil }
	h.kv.setStr("twitch:5:moderators", "{not json")
	if got := h.c.RemoveChannelModerator(context.Background(), "5", "2"); got.Message != "Internal server error" || got.Type != "error" {
		t.Fatalf("result %+v", got)
	}
}
