package functions

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/activity"
	"dimacron/internal/platform"
)

type chatTTSActivityEmoteCache struct {
	client redis.UniversalClient
}

func (c chatTTSActivityEmoteCache) Get(ctx context.Context, key string) (string, error) {
	if c.client == nil {
		return "", errors.New("cache client is not configured")
	}
	value, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return value, err
}

func (c chatTTSActivityEmoteCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if c.client == nil {
		return errors.New("cache client is not configured")
	}
	return c.client.Set(ctx, key, value, ttl).Err()
}

func chatGlobalEmoteNames(ctx context.Context, env *platform.Env) []string {
	if env == nil || env.Cache == nil {
		return []string{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := env.Cache.Client(ctx, "TtsEmotes")
	if err != nil || client == nil {
		return []string{}
	}
	key := "twitch:global:tts:emotes"
	cached, err := client.Get(ctx, key).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return []string{}
	}
	if err == nil && cached != "" {
		var parsed any
		if parseErr := json.Unmarshal([]byte(cached), &parsed); parseErr != nil {
			return []string{}
		}
		if list, ok := parsed.([]any); ok {
			names := make([]string, 0, len(list))
			allStrings := true
			for _, item := range list {
				text, okText := item.(string)
				if !okText {
					allStrings = false
					break
				}
				names = append(names, text)
			}
			if allStrings {
				return names
			}
		}
	}
	names := make([]string, 0)
	succeeded := false
	if env.Twitch != nil {
		fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		response, fetchErr := twitchDirectHelix(
			fetchCtx,
			env.Twitch,
			platform.TwitchAuth{Kind: platform.TwitchAuthApp},
			"GET",
			"chat/emotes/global",
			nil,
			nil,
		)
		cancel()
		if fetchErr == nil && response.Status >= 200 && response.Status < 300 {
			var body map[string]any
			if json.Unmarshal(response.Body, &body) == nil && body != nil {
				if rawData, ok := body["data"]; ok {
					if items, okItems := rawData.(bson.A); okItems {
						rawData = []any(items)
					}
					if items, okItems := rawData.([]any); okItems {
						filtered := make([]string, 0, len(items))
						valid := true
						for _, item := range items {
							entry, okEntry := item.(map[string]any)
							if !okEntry {
								valid = false
								break
							}
							if name, okName := entry["name"].(string); okName && name != "" {
								filtered = append(filtered, name)
							}
						}
						if valid {
							names = filtered
							succeeded = true
						}
					}
				}
			}
		}
	}
	encoded, encodeErr := chatMarshalJSONNoEscape(names)
	if encodeErr != nil {
		return []string{}
	}
	ttl := 60 * time.Second
	if succeeded {
		ttl = time.Hour
	}
	if setErr := client.Set(ctx, key, string(encoded), ttl).Err(); setErr != nil {
		return []string{}
	}
	return names
}

func chatChannelEmoteNames(ctx context.Context, env *platform.Env, channelID string) []string {
	if env == nil || env.Cache == nil {
		return []string{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := env.Cache.Client(ctx, "ChannelEmotes")
	if err != nil || client == nil {
		return []string{}
	}
	var clock platform.Clock = platform.RealClock{}
	if env.Clock != nil {
		clock = env.Clock
	}
	loader := activity.NewCatalogLoader(
		chatTTSActivityEmoteCache{client: client},
		env.Twitch,
		clock,
	)
	catalog, err := loader.Get(ctx, channelID)
	if err != nil {
		return []string{}
	}
	names := make([]string, 0, len(catalog.Emotes))
	for _, emote := range catalog.Emotes {
		names = append(names, emote.Name)
	}
	return names
}

func chatTTSGetEmoteNames(ctx context.Context, env *platform.Env, channelID string) []string {
	global := chatGlobalEmoteNames(ctx, env)
	channel := chatChannelEmoteNames(ctx, env, channelID)
	seen := make(map[string]struct{}, len(global)+len(channel))
	combined := make([]string, 0, len(global)+len(channel))
	for _, name := range global {
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		combined = append(combined, name)
	}
	for _, name := range channel {
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		combined = append(combined, name)
	}
	return combined
}
