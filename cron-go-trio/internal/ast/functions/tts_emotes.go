package functions

import (
	"encoding/json"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"golang.org/x/sync/singleflight"
)

func ttsEmotes(d Deps) func(*ast.Call) []string {
	catalog := activity.EmoteCatalogs(d.Env, activity.AppHelix(d.Twitch))
	var global singleflight.Group
	return func(c *ast.Call) []string {
		raw, _, _ := global.Do("global", func() (any, error) { return ttsGlobalEmotes(c, d), nil })
		names := append([]string(nil), raw.([]string)...)
		for _, emote := range catalog(c.Ctx, c.Exec.BroadcasterID).Emotes {
			names = append(names, emote.Name)
		}
		return names
	}
}

func ttsGlobalEmotes(c *ast.Call, d Deps) []string {
	const key = "twitch:global:tts:emotes"
	client, err := cache(c, d)
	if err != nil {
		return nil
	}
	if data, err := client.Get(c.Ctx, key).Bytes(); err == nil {
		var cached []string
		if json.Unmarshal(data, &cached) == nil && cached != nil {
			return cached
		}
	}
	names := []string{}
	ttl := time.Minute
	if cred, err := d.Twitch.AppCredential(c.Ctx); err == nil {
		resp, err := d.Twitch.Helix(c.Ctx, cred, twitch.Request{Path: "chat/emotes/global", Timeout: 3 * time.Second})
		var body struct {
			Data []map[string]any `json:"data"`
		}
		if err == nil && resp.OK() && resp.Decode(&body) == nil && body.Data != nil {
			ttl = time.Hour
			for _, row := range body.Data {
				if name := doc.String(row, "name"); name != "" {
					names = append(names, name)
				}
			}
		}
	}
	raw, _ := doc.Marshal(names)
	if err := client.Set(c.Ctx, key, raw, ttl).Err(); err != nil {
		return nil
	}
	return names
}
