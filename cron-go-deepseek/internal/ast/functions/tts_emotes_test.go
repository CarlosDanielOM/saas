package functions

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

type chatTestEmoteRedis struct {
	redis.UniversalClient
	values map[string]string
	ttls   map[string]time.Duration
}

func (c *chatTestEmoteRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	cmd := redis.NewStringCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	value, ok := c.values[key]
	if !ok {
		cmd.SetErr(redis.Nil)
		return cmd
	}
	cmd.SetVal(value)
	return cmd
}

func (c *chatTestEmoteRedis) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	cmd := redis.NewStatusCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	text, _ := value.(string)
	c.values[key] = text
	c.ttls[key] = expiration
	cmd.SetVal("OK")
	return cmd
}

type chatTestEmoteCache struct {
	client redis.UniversalClient
	err    error
}

func (c *chatTestEmoteCache) Client(context.Context, string) (redis.UniversalClient, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.client, nil
}

func TestChatGlobalEmoteNamesCacheAndErrors(t *testing.T) {
	ctx := context.Background()
	redisClient := &chatTestEmoteRedis{values: map[string]string{}, ttls: map[string]time.Duration{}}
	twitch := &chatTestTwitch{handler: func(call chatTestTwitchCall) (platform.HelixResponse, error) {
		if call.path != "chat/emotes/global" || call.auth.Kind != platform.TwitchAuthApp {
			return platform.HelixResponse{Status: http.StatusNotFound}, nil
		}
		return platform.HelixResponse{
			Status: http.StatusOK,
			Body:   []byte(`{"data":[{"name":"Kappa"},{"name":"ñandú😀"},{"name":""},{"name":5}]}`),
		}, nil
	}}
	env := &platform.Env{
		Twitch: twitch,
		Cache:  &chatTestEmoteCache{client: redisClient},
		Vars:   platform.MapVars{},
	}
	names := chatGlobalEmoteNames(ctx, env)
	if len(names) != 2 || names[0] != "Kappa" || names[1] != "ñandú😀" {
		t.Fatalf("global emote names = %#v", names)
	}
	if len(twitch.calls) != 1 || twitch.calls[0].path != "chat/emotes/global" {
		t.Fatalf("twitch calls = %#v", twitch.calls)
	}
	if redisClient.ttls["twitch:global:tts:emotes"] != time.Hour {
		t.Fatalf("success TTL = %v", redisClient.ttls["twitch:global:tts:emotes"])
	}
	cached := redisClient.values["twitch:global:tts:emotes"]
	if cached != `["Kappa","ñandú😀"]` {
		t.Fatalf("cached names = %q", cached)
	}

	// A valid cached JSON array avoids the provider call.
	twitch.calls = nil
	names = chatGlobalEmoteNames(ctx, env)
	if len(names) != 2 || len(twitch.calls) != 0 {
		t.Fatalf("cached read = %#v calls=%d", names, len(twitch.calls))
	}

	// A failed provider fetch caches an empty list briefly and returns no names.
	failingRedis := &chatTestEmoteRedis{values: map[string]string{}, ttls: map[string]time.Duration{}}
	twitch.handler = func(chatTestTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusServiceUnavailable}, nil
	}
	env.Cache = &chatTestEmoteCache{client: failingRedis}
	names = chatGlobalEmoteNames(ctx, env)
	if len(names) != 0 {
		t.Fatalf("failed fetch names = %#v", names)
	}
	if failingRedis.values["twitch:global:tts:emotes"] != "[]" || failingRedis.ttls["twitch:global:tts:emotes"] != time.Minute {
		t.Fatalf("failure cache = %q ttl=%v", failingRedis.values["twitch:global:tts:emotes"], failingRedis.ttls["twitch:global:tts:emotes"])
	}

	// Corrupt cached JSON is caught like JSON.parse in the baseline and returns empty without fetching.
	corruptRedis := &chatTestEmoteRedis{values: map[string]string{"twitch:global:tts:emotes": "{bad"}, ttls: map[string]time.Duration{}}
	twitch.calls = nil
	env.Cache = &chatTestEmoteCache{client: corruptRedis}
	if names := chatGlobalEmoteNames(ctx, env); len(names) != 0 || len(twitch.calls) != 0 {
		t.Fatalf("corrupt cache names = %#v calls=%d", names, len(twitch.calls))
	}

	// Cache errors and missing dependencies yield an empty list without panic.
	env.Cache = &chatTestEmoteCache{err: errors.New("cache down")}
	if names := chatGlobalEmoteNames(ctx, env); len(names) != 0 {
		t.Fatalf("cache error names = %#v", names)
	}
	env.Cache = nil
	if names := chatGlobalEmoteNames(ctx, env); len(names) != 0 {
		t.Fatalf("nil cache names = %#v", names)
	}
	if names := chatChannelEmoteNames(ctx, env, "123"); len(names) != 0 {
		t.Fatalf("nil cache channel names = %#v", names)
	}
	if names := chatTTSGetEmoteNames(ctx, env, "123"); len(names) != 0 {
		t.Fatalf("nil cache combined names = %#v", names)
	}
}
