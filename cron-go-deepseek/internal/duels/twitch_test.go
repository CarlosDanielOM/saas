package duels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type helixCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type fakeHelixClient struct {
	calls   []helixCall
	handler func(call helixCall, ctx context.Context) (platform.HelixResponse, error)
}

func (f *fakeHelixClient) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	copiedQuery := url.Values{}
	for key, values := range query {
		copiedQuery[key] = append([]string(nil), values...)
	}
	call := helixCall{auth: auth, method: method, path: path, query: copiedQuery, body: body}
	f.calls = append(f.calls, call)
	if f.handler != nil {
		return f.handler(call, ctx)
	}
	return platform.HelixResponse{Status: http.StatusOK, Header: http.Header{}, Body: []byte{}}, nil
}

func (f *fakeHelixClient) snapshot() []helixCall {
	return append([]helixCall(nil), f.calls...)
}

type fakeCacheProvider struct {
	client redis.UniversalClient
	calls  []string
	err    error
}

func (f *fakeCacheProvider) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	f.calls = append(f.calls, caller)
	if f.err != nil {
		return nil, f.err
	}
	return f.client, nil
}

type fakeTwitchRedis struct {
	redis.UniversalClient
	strings map[string]string
	sets    map[string]map[string]bool
	hashes  map[string]map[string]string
	ttls    map[string]time.Duration
	errs    map[string]error
	calls   []string
}

func newFakeTwitchRedis() *fakeTwitchRedis {
	return &fakeTwitchRedis{
		strings: map[string]string{},
		sets:    map[string]map[string]bool{},
		hashes:  map[string]map[string]string{},
		ttls:    map[string]time.Duration{},
		errs:    map[string]error{},
	}
}

func redisErr(r *fakeTwitchRedis, name string) error {
	if r.errs == nil {
		return nil
	}
	return r.errs[name]
}

func (r *fakeTwitchRedis) Get(_ context.Context, key string) *redis.StringCmd {
	r.calls = append(r.calls, "get:"+key)
	if err := redisErr(r, "get"); err != nil {
		return redis.NewStringResult("", err)
	}
	value, ok := r.strings[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(value, nil)
}

func (r *fakeTwitchRedis) Set(_ context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	r.calls = append(r.calls, "set:"+key)
	if err := redisErr(r, "set"); err != nil {
		return redis.NewStatusResult("", err)
	}
	r.strings[key] = fmt.Sprint(value)
	r.ttls[key] = expiration
	return redis.NewStatusResult("OK", nil)
}

func (r *fakeTwitchRedis) Del(_ context.Context, keys ...string) *redis.IntCmd {
	r.calls = append(r.calls, "del:"+strings.Join(keys, ","))
	if err := redisErr(r, "del"); err != nil {
		return redis.NewIntResult(0, err)
	}
	var deleted int64
	for _, key := range keys {
		if _, ok := r.strings[key]; ok {
			delete(r.strings, key)
			deleted++
		}
		if _, ok := r.sets[key]; ok {
			delete(r.sets, key)
			deleted++
		}
		if _, ok := r.hashes[key]; ok {
			delete(r.hashes, key)
			deleted++
		}
	}
	return redis.NewIntResult(deleted, nil)
}

func (r *fakeTwitchRedis) SAdd(_ context.Context, key string, members ...interface{}) *redis.IntCmd {
	names := make([]string, 0, len(members))
	for _, member := range members {
		names = append(names, fmt.Sprint(member))
	}
	r.calls = append(r.calls, "sadd:"+key+":"+strings.Join(names, ","))
	if err := redisErr(r, "sadd"); err != nil {
		return redis.NewIntResult(0, err)
	}
	if r.sets[key] == nil {
		r.sets[key] = map[string]bool{}
	}
	var added int64
	for _, name := range names {
		if !r.sets[key][name] {
			r.sets[key][name] = true
			added++
		}
	}
	return redis.NewIntResult(added, nil)
}

func (r *fakeTwitchRedis) Expire(_ context.Context, key string, expiration time.Duration) *redis.BoolCmd {
	r.calls = append(r.calls, "expire:"+key)
	if err := redisErr(r, "expire"); err != nil {
		return redis.NewBoolResult(false, err)
	}
	r.ttls[key] = expiration
	return redis.NewBoolResult(true, nil)
}

func (r *fakeTwitchRedis) HSet(_ context.Context, key string, values ...interface{}) *redis.IntCmd {
	r.calls = append(r.calls, "hset:"+key)
	if err := redisErr(r, "hset"); err != nil {
		return redis.NewIntResult(0, err)
	}
	if r.hashes[key] == nil {
		r.hashes[key] = map[string]string{}
	}
	if len(values) == 1 {
		if mapping, ok := values[0].(map[string]any); ok {
			for field, value := range mapping {
				r.hashes[key][field] = fmt.Sprint(value)
			}
			return redis.NewIntResult(int64(len(mapping)), nil)
		}
		if mapping, ok := values[0].(map[string]string); ok {
			for field, value := range mapping {
				r.hashes[key][field] = value
			}
			return redis.NewIntResult(int64(len(mapping)), nil)
		}
	}
	for index := 0; index+1 < len(values); index += 2 {
		r.hashes[key][fmt.Sprint(values[index])] = fmt.Sprint(values[index+1])
	}
	return redis.NewIntResult(int64(len(values)/2), nil)
}

func (r *fakeTwitchRedis) SIsMember(_ context.Context, key string, member interface{}) *redis.BoolCmd {
	value := fmt.Sprint(member)
	r.calls = append(r.calls, "sismember:"+key+":"+value)
	if err := redisErr(r, "sismember"); err != nil {
		return redis.NewBoolResult(false, err)
	}
	return redis.NewBoolResult(r.sets[key][value], nil)
}

func (r *fakeTwitchRedis) SRem(_ context.Context, key string, members ...interface{}) *redis.IntCmd {
	names := make([]string, 0, len(members))
	for _, member := range members {
		names = append(names, fmt.Sprint(member))
	}
	r.calls = append(r.calls, "srem:"+key+":"+strings.Join(names, ","))
	if err := redisErr(r, "srem"); err != nil {
		return redis.NewIntResult(0, err)
	}
	var removed int64
	for _, name := range names {
		if r.sets[key][name] {
			delete(r.sets[key], name)
			removed++
		}
	}
	return redis.NewIntResult(removed, nil)
}

func (r *fakeTwitchRedis) SMembers(_ context.Context, key string) *redis.StringSliceCmd {
	r.calls = append(r.calls, "smembers:"+key)
	if err := redisErr(r, "smembers"); err != nil {
		return redis.NewStringSliceResult(nil, err)
	}
	out := make([]string, 0, len(r.sets[key]))
	for name := range r.sets[key] {
		out = append(out, name)
	}
	sort.Strings(out)
	return redis.NewStringSliceResult(out, nil)
}

func (r *fakeTwitchRedis) HGetAll(_ context.Context, key string) *redis.MapStringStringCmd {
	r.calls = append(r.calls, "hgetall:"+key)
	if err := redisErr(r, "hgetall"); err != nil {
		return redis.NewMapStringStringResult(nil, err)
	}
	out := map[string]string{}
	for field, value := range r.hashes[key] {
		out[field] = value
	}
	return redis.NewMapStringStringResult(out, nil)
}

func (r *fakeTwitchRedis) HDel(_ context.Context, key string, fields ...string) *redis.IntCmd {
	r.calls = append(r.calls, "hdel:"+key+":"+strings.Join(fields, ","))
	if err := redisErr(r, "hdel"); err != nil {
		return redis.NewIntResult(0, err)
	}
	var removed int64
	for _, field := range fields {
		if _, ok := r.hashes[key][field]; ok {
			delete(r.hashes[key], field)
			removed++
		}
	}
	return redis.NewIntResult(removed, nil)
}

func newEnvTwitchForTest(helix platform.Twitch, cache platform.Cache) (*EnvTwitch, *fakeDuelLogger) {
	logger := &fakeDuelLogger{}
	env := &platform.Env{Log: logger, Twitch: helix, Cache: cache}
	return NewEnvTwitch(env), logger
}

func jsonBody(t *testing.T, body any) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(encoded)
}

func TestEnvTwitchBanUsesBotIdentityAndExactBody(t *testing.T) {
	helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusOK, Header: http.Header{}, Body: []byte(`{"data":[{"user_id":"user-é"}]}`)}, nil
	}}
	adapter, _ := newEnvTwitchForTest(helix, nil)
	response := adapter.Ban(context.Background(), "123", "user-é", 300, "Duel")
	if response.Error {
		t.Fatalf("ban failed: %+v", response)
	}
	calls := helix.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	call := calls[0]
	if call.auth.Kind != platform.TwitchAuthModerator || call.method != http.MethodPost || call.path != "moderation/bans" {
		t.Fatalf("call = %+v", call)
	}
	if call.query.Get("broadcaster_id") != "123" || call.query.Get("moderator_id") != TwitchBotAccountID {
		t.Fatalf("query = %v", call.query)
	}
	wantBody := `{"data":{"user_id":"user-é","duration":300,"reason":"Duel"}}`
	if got := jsonBody(t, call.body); got != wantBody {
		t.Fatalf("body = %s want %s", got, wantBody)
	}

	helix.calls = nil
	response = adapter.Ban(context.Background(), "123", "u", 0, "")
	if response.Error {
		t.Fatalf("ban zero failed: %+v", response)
	}
	second := helix.snapshot()[0]
	wantZeroBody := `{"data":{"user_id":"u"}}`
	if got := jsonBody(t, second.body); got != wantZeroBody {
		t.Fatalf("zero body = %s want %s", got, wantZeroBody)
	}
}

func TestEnvTwitchBanProviderErrors(t *testing.T) {
	t.Run("non-2xx with message", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":"bad_request","message":"Invalid ban"}`)}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, nil)
		response := adapter.Ban(context.Background(), "123", "u", 60, "Duel")
		if !response.Error || response.Message != "Invalid ban" || response.Status != 400 || response.Type != "bad_request" {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("non-2xx status text fallback", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: http.StatusInternalServerError, Body: []byte{}}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, nil)
		response := adapter.Ban(context.Background(), "123", "u", 60, "Duel")
		if !response.Error || response.Message != "Internal Server Error" || response.Status != 500 {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("bot auth error is permission error", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{}, &twitchclient.AuthError{
				Kind: platform.TwitchAuthBot, Status: 403, Message: "Bot's account does not have the permissions required",
			}
		}}
		adapter, _ := newEnvTwitchForTest(helix, nil)
		response := adapter.Ban(context.Background(), "123", "u", 60, "Duel")
		if !response.Error || response.Message != "Bot's account does not have the permissions required" ||
			response.Status != 403 || response.Type != "permission_error" {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("transport error is internal", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{}, errors.New("network down")
		}}
		adapter, logger := newEnvTwitchForTest(helix, nil)
		response := adapter.Ban(context.Background(), "123", "u", 60, "Duel")
		if !response.Error || response.Message != "Internal server error" || response.Type != "error" {
			t.Fatalf("response = %+v", response)
		}
		if len(logger.entries) != 1 || logger.entries[0].fields["function"] != "ban" {
			t.Fatalf("logs = %+v", logger.entries)
		}
	})
}

func TestEnvTwitchUserLookupsProviderErrorsAndMultibyte(t *testing.T) {
	helix := &fakeHelixClient{handler: func(call helixCall, _ context.Context) (platform.HelixResponse, error) {
		if call.path != "users" {
			t.Fatalf("path = %q", call.path)
		}
		if call.query.Get("login") == "ána😀" {
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"id":"42","login":"ána😀","display_name":"Ána 😀"}]}`)}, nil
		}
		return platform.HelixResponse{Status: http.StatusUnauthorized, Body: []byte(`{"error":"Unauthorized","message":"Invalid OAuth token","status":401}`)}, nil
	}}
	adapter, _ := newEnvTwitchForTest(helix, nil)
	response := adapter.GetUserByLogin(context.Background(), "ána😀")
	if response.Error || response.User == nil || response.User.ID != "42" || response.User.Login != "ána😀" || response.User.DisplayName != "Ána 😀" {
		t.Fatalf("response = %+v", response)
	}
	call := helix.snapshot()[0]
	if call.auth.Kind != platform.TwitchAuthApp || call.method != http.MethodGet || call.path != "users" {
		t.Fatalf("call = %+v", call)
	}
	errResponse := adapter.GetUserByLogin(context.Background(), "missing")
	if !errResponse.Error || errResponse.Message != "Invalid OAuth token" || errResponse.Status != 401 {
		t.Fatalf("error response = %+v", errResponse)
	}

	t.Run("empty data not found", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, nil)
		response := adapter.GetUserByLogin(context.Background(), "nobody")
		if !response.Error || response.Message != "User not found" {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("invalid json", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`not json`)}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, nil)
		response := adapter.GetUserByLogin(context.Background(), "x")
		if !response.Error || response.Message != "Internal server error" {
			t.Fatalf("response = %+v", response)
		}
		byID := adapter.GetUserByID(context.Background(), "42")
		if !byID.Error || byID.Message != "Internal server error" {
			t.Fatalf("byID = %+v", byID)
		}
	})
}

func TestEnvTwitchChannelModerators(t *testing.T) {
	redisClient := newFakeTwitchRedis()
	cache := &fakeCacheProvider{client: redisClient}
	helix := &fakeHelixClient{handler: func(call helixCall, _ context.Context) (platform.HelixResponse, error) {
		if call.query.Get("broadcaster_id") == "123" {
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"user_id":"9","user_login":"modé","user_name":"Mod 😀"}]}`)}, nil
		}
		return platform.HelixResponse{Status: http.StatusUnauthorized, Body: []byte(`{"error":"Unauthorized","message":"Missing scope"}`)}, nil
	}}
	adapter, _ := newEnvTwitchForTest(helix, cache)
	response := adapter.GetChannelModerators(context.Background(), "123", []string{"9", "10"})
	if response.Error || len(response.Data) != 1 || response.Data[0].UserID != "9" ||
		response.Data[0].UserLogin != "modé" || response.Data[0].UserName != "Mod 😀" {
		t.Fatalf("response = %+v", response)
	}
	call := helix.snapshot()[0]
	if call.auth.Kind != platform.TwitchAuthStreamer || call.auth.ChannelID != "123" ||
		call.method != http.MethodGet || call.path != "moderation/moderators" {
		t.Fatalf("call = %+v", call)
	}
	if call.query.Get("broadcaster_id") != "123" || strings.Join(call.query["user_id"], ",") != "9,10" {
		t.Fatalf("query = %v", call.query)
	}
	if len(cache.calls) != 1 || cache.calls[0] != "getChannelModerators" {
		t.Fatalf("cache calls = %v", cache.calls)
	}

	providerError := adapter.GetChannelModerators(context.Background(), "other", nil)
	if !providerError.Error || providerError.Message != "Missing scope" {
		t.Fatalf("provider error = %+v", providerError)
	}

	t.Run("streamer auth error", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{}, &twitchclient.AuthError{
				Kind: platform.TwitchAuthStreamer, Status: 403, Message: "Streamer not found for ID: 123",
			}
		}}
		cache := &fakeCacheProvider{client: newFakeTwitchRedis()}
		adapter, _ := newEnvTwitchForTest(helix, cache)
		response := adapter.GetChannelModerators(context.Background(), "123", nil)
		if !response.Error || response.Message != "Streamer not found for ID: 123" || response.Status != 403 {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("cache outage fails before provider", func(t *testing.T) {
		helix := &fakeHelixClient{}
		cache := &fakeCacheProvider{err: errors.New("cache down")}
		adapter, _ := newEnvTwitchForTest(helix, cache)
		response := adapter.GetChannelModerators(context.Background(), "123", nil)
		if !response.Error || response.Message != "Internal server error" {
			t.Fatalf("response = %+v", response)
		}
		if len(helix.snapshot()) != 0 {
			t.Fatalf("provider must not be called on cache failure")
		}
	})
}

func TestEnvTwitchAddModeratorUpdatesModeratorCache(t *testing.T) {
	redisClient := newFakeTwitchRedis()
	jsonKey := "twitch:123:moderators"
	redisClient.strings[jsonKey] = `{"error":false,"message":"Success","data":[{"user_id":"1","user_login":"old","user_name":"Old"}],"ids":["1"],"logins":["old"],"displayNames":["Old"]}`
	cache := &fakeCacheProvider{client: redisClient}
	helix := &fakeHelixClient{handler: func(call helixCall, _ context.Context) (platform.HelixResponse, error) {
		if call.method == http.MethodPost && call.path == "moderation/moderators" {
			return platform.HelixResponse{Status: http.StatusNoContent}, nil
		}
		if call.method == http.MethodGet && call.path == "users" && call.query.Get("id") == "user-😀" {
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"id":"user-😀","login":"modé","display_name":"Mod É"}]}`)}, nil
		}
		return platform.HelixResponse{Status: http.StatusNotFound, Body: []byte(`{"data":[]}`)}, nil
	}}
	adapter, _ := newEnvTwitchForTest(helix, cache)
	response := adapter.AddModerator(context.Background(), "123", "user-😀")
	if response.Error || response.Status != http.StatusOK {
		t.Fatalf("response = %+v", response)
	}
	calls := helix.snapshot()
	if len(calls) != 2 {
		t.Fatalf("helix calls = %+v", calls)
	}
	post := calls[0]
	if post.auth.Kind != platform.TwitchAuthStreamer || post.auth.ChannelID != "123" ||
		post.method != http.MethodPost || post.path != "moderation/moderators" ||
		post.query.Get("broadcaster_id") != "123" || post.query.Get("user_id") != "user-😀" {
		t.Fatalf("post = %+v", post)
	}
	get := calls[1]
	if get.auth.Kind != platform.TwitchAuthApp || get.query.Get("id") != "user-😀" {
		t.Fatalf("get = %+v", get)
	}
	if len(cache.calls) != 1 || cache.calls[0] != "addModerator" {
		t.Fatalf("cache callers = %v", cache.calls)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(redisClient.strings[jsonKey]), &parsed); err != nil {
		t.Fatalf("cached json: %v", err)
	}
	data := parsed["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("cached data = %#v", data)
	}
	newMod := data[1].(map[string]any)
	if newMod["user_id"] != "user-😀" || newMod["user_login"] != "modé" || newMod["user_name"] != "Mod É" {
		t.Fatalf("new mod = %#v", newMod)
	}
	if ids := parsed["ids"].([]any); len(ids) != 2 || ids[1] != "user-😀" {
		t.Fatalf("ids = %#v", ids)
	}
	if logins := parsed["logins"].([]any); len(logins) != 2 || logins[1] != "modé" {
		t.Fatalf("logins = %#v", logins)
	}
	if names := parsed["displayNames"].([]any); len(names) != 2 || names[1] != "Mod É" {
		t.Fatalf("displayNames = %#v", names)
	}
	if !redisClient.sets["twitch:123:moderators:ids"]["user-😀"] ||
		!redisClient.sets["twitch:123:moderators:logins"]["modé"] ||
		redisClient.hashes["twitch:123:moderators:mapping"]["modé"] != "user-😀" {
		t.Fatalf("cache side effects = %#v %#v", redisClient.sets, redisClient.hashes)
	}
	for _, key := range []string{jsonKey, "twitch:123:moderators:ids", "twitch:123:moderators:logins", "twitch:123:moderators:mapping"} {
		if redisClient.ttls[key] != 7200*time.Second {
			t.Fatalf("ttl %s = %v", key, redisClient.ttls[key])
		}
	}
}

func TestEnvTwitchAddModeratorProviderAndCacheErrors(t *testing.T) {
	t.Run("auth error", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{}, &twitchclient.AuthError{
				Kind: platform.TwitchAuthStreamer, Status: 403, Message: "Streamer not found for ID: 123",
			}
		}}
		adapter, _ := newEnvTwitchForTest(helix, &fakeCacheProvider{client: newFakeTwitchRedis()})
		response := adapter.AddModerator(context.Background(), "123", "9")
		if !response.Error || response.Message != "Streamer not found for ID: 123" || response.Status != 403 {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("non-204 provider error", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":"bad","message":"Cannot add"}`)}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, &fakeCacheProvider{client: newFakeTwitchRedis()})
		response := adapter.AddModerator(context.Background(), "123", "9")
		if !response.Error || response.Message != "Cannot add" || response.Status != 400 {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("user lookup failure still succeeds without cache", func(t *testing.T) {
		redisClient := newFakeTwitchRedis()
		cache := &fakeCacheProvider{client: redisClient}
		helix := &fakeHelixClient{handler: func(call helixCall, _ context.Context) (platform.HelixResponse, error) {
			if call.method == http.MethodPost {
				return platform.HelixResponse{Status: http.StatusNoContent}, nil
			}
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, cache)
		response := adapter.AddModerator(context.Background(), "123", "missing")
		if response.Error || response.Status != http.StatusOK {
			t.Fatalf("response = %+v", response)
		}
		if len(cache.calls) != 0 || len(redisClient.calls) != 0 {
			t.Fatalf("cache must not be touched: %v %v", cache.calls, redisClient.calls)
		}
	})
	t.Run("cache json failure becomes internal error", func(t *testing.T) {
		redisClient := newFakeTwitchRedis()
		redisClient.strings["twitch:123:moderators"] = `not json`
		helix := &fakeHelixClient{handler: func(call helixCall, _ context.Context) (platform.HelixResponse, error) {
			if call.method == http.MethodPost {
				return platform.HelixResponse{Status: http.StatusNoContent}, nil
			}
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"id":"9","login":"u","display_name":"U"}]}`)}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, &fakeCacheProvider{client: redisClient})
		response := adapter.AddModerator(context.Background(), "123", "9")
		if !response.Error || response.Message != "Internal server error" || response.Status != 500 {
			t.Fatalf("response = %+v", response)
		}
	})
}

func TestEnvTwitchIsEditorLogin(t *testing.T) {
	redisClient := newFakeTwitchRedis()
	redisClient.sets["twitch:123:editors"] = map[string]bool{"alice": true}
	cache := &fakeCacheProvider{client: redisClient}
	adapter, _ := newEnvTwitchForTest(&fakeHelixClient{}, cache)

	isEditor, err := adapter.IsEditorLogin(context.Background(), "123", "Alice")
	if err != nil || !isEditor {
		t.Fatalf("isEditor=%v err=%v", isEditor, err)
	}
	if len(cache.calls) != 1 || cache.calls[0] != "duel-timeout" {
		t.Fatalf("cache calls = %v", cache.calls)
	}
	if !strings.Contains(strings.Join(redisClient.calls, "|"), "sismember:twitch:123:editors:alice") {
		t.Fatalf("redis calls = %v", redisClient.calls)
	}
	isEditor, err = adapter.IsEditorLogin(context.Background(), "123", "bob")
	if err != nil || isEditor {
		t.Fatalf("bob isEditor=%v err=%v", isEditor, err)
	}
	before := len(redisClient.calls)
	isEditor, err = adapter.IsEditorLogin(context.Background(), "123", "")
	if err != nil || isEditor || len(redisClient.calls) != before {
		t.Fatalf("empty login=%v err=%v calls=%v", isEditor, err, redisClient.calls)
	}
	if len(cache.calls) != 3 {
		t.Fatalf("empty login must still acquire cache client: %v", cache.calls)
	}
	redisClient.errs["sismember"] = errors.New("redis down")
	if _, err := adapter.IsEditorLogin(context.Background(), "123", "alice"); err == nil || err.Error() != "redis down" {
		t.Fatalf("sismember err = %v", err)
	}
	cacheErr := &fakeCacheProvider{err: errors.New("no cache")}
	adapter, _ = newEnvTwitchForTest(&fakeHelixClient{}, cacheErr)
	if _, err := adapter.IsEditorLogin(context.Background(), "123", "alice"); err == nil || err.Error() != "no cache" {
		t.Fatalf("cache err = %v", err)
	}
}

func TestEnvTwitchRemoveModeratorUsesStreamerTokenAndCacheInvalidation(t *testing.T) {
	redisClient := newFakeTwitchRedis()
	cache := &fakeCacheProvider{client: redisClient}
	helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusNoContent}, nil
	}}
	adapter, _ := newEnvTwitchForTest(helix, cache)
	response := adapter.RemoveModerator(context.Background(), "123", "999")
	if response.Error || response.Message != "Moderator removed" {
		t.Fatalf("response = %+v", response)
	}
	call := helix.snapshot()[0]
	if call.auth.Kind != platform.TwitchAuthStreamer || call.auth.ChannelID != "123" ||
		call.method != http.MethodDelete || call.path != "moderation/moderators" ||
		call.query.Get("broadcaster_id") != "123" || call.query.Get("user_id") != "999" {
		t.Fatalf("call = %+v", call)
	}
	joined := strings.Join(redisClient.calls, "|")
	for _, expected := range []string{
		"get:twitch:123:moderators",
		"srem:twitch:123:moderators:ids:999",
		"smembers:twitch:123:moderators:logins",
		"hgetall:twitch:123:moderators:mapping",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("missing cache call %q in %s", expected, joined)
		}
	}
	if len(cache.calls) == 0 || cache.calls[0] != "removeChannelModerator" {
		t.Fatalf("cache caller = %v", cache.calls)
	}

	t.Run("provider error", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{Status: http.StatusForbidden, Body: []byte(`{"error":"Forbidden","message":"missing scope","status":403}`)}, nil
		}}
		adapter, _ := newEnvTwitchForTest(helix, &fakeCacheProvider{client: newFakeTwitchRedis()})
		response := adapter.RemoveModerator(context.Background(), "123", "999")
		if !response.Error || response.Message != "missing scope" || response.Status != 403 || response.Type != "Forbidden" {
			t.Fatalf("response = %+v", response)
		}
	})
	t.Run("auth error", func(t *testing.T) {
		helix := &fakeHelixClient{handler: func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
			return platform.HelixResponse{}, &twitchclient.AuthError{
				Kind: platform.TwitchAuthStreamer, Status: 403, Message: "Streamer not found",
			}
		}}
		adapter, _ := newEnvTwitchForTest(helix, &fakeCacheProvider{client: newFakeTwitchRedis()})
		response := adapter.RemoveModerator(context.Background(), "123", "999")
		if !response.Error || response.Message != "Streamer not found" || response.Status != 403 {
			t.Fatalf("response = %+v", response)
		}
	})
}

func TestEnvTwitchSendChatSystemMessage(t *testing.T) {
	helix := &fakeHelixClient{handler: func(call helixCall, _ context.Context) (platform.HelixResponse, error) {
		if call.path != "chat/messages" {
			t.Fatalf("path = %q", call.path)
		}
		return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"is_sent":true,"message_id":"m1"}]}`)}, nil
	}}
	adapter, _ := newEnvTwitchForTest(helix, nil)
	response := adapter.SendChat(context.Background(), "123", "¡Hola 😀!")
	if response.Error || response.Message != "Message sent" || response.Status != http.StatusOK {
		t.Fatalf("response = %+v", response)
	}
	calls := helix.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	call := calls[0]
	if call.auth.Kind != platform.TwitchAuthApp || call.method != http.MethodPost || call.path != "chat/messages" {
		t.Fatalf("call = %+v", call)
	}
	wantBody := `{"broadcaster_id":"123","sender_id":"698614112","message":"¡Hola 😀!","for_source_only":true}`
	if got := jsonBody(t, call.body); got != wantBody {
		t.Fatalf("body = %s want %s", got, wantBody)
	}

	empty := adapter.SendChat(context.Background(), "123", "   ")
	if empty.Error || empty.Message != "AST message delivered" {
		t.Fatalf("empty response = %+v", empty)
	}
	if len(helix.snapshot()) != 1 {
		t.Fatalf("whitespace message must not call Twitch")
	}

	helix.handler = func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":"bad","message":"Rejected 😀"}`)}, nil
	}
	rejected := adapter.SendChat(context.Background(), "123", "hello")
	if !rejected.Error || rejected.Message != "Rejected 😀" || rejected.Status != http.StatusBadRequest || rejected.Type != "bad" {
		t.Fatalf("rejected = %+v", rejected)
	}

	helix.handler = func(_ helixCall, _ context.Context) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"is_sent":false,"message_id":"m2","drop_reason":{"message":"held 😀"}}]}`)}, nil
	}
	held := adapter.SendChat(context.Background(), "123", "hello")
	if !held.Error || held.Message != "Message held for moderation review by Twitch" || held.Type != "held_for_moderation" {
		t.Fatalf("held = %+v", held)
	}
}
