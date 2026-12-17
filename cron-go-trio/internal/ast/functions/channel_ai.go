package functions

import (
	"cmp"
	"encoding/json"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/ast"
	"dimacron/internal/commandai"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

func channelAI(c *ast.Call, d Deps, prompt string) (ast.Value, error) {
	if prompt == "" {
		return "[AI: No prompt provided]", nil
	}
	streamer, err := d.Twitch.Account(c.Ctx, c.Exec.BroadcasterID)
	if err != nil || streamer == nil {
		return "[AI: Streamer context unavailable]", nil
	}
	sender, _ := d.Chat.(ast.ReferenceExecutor)
	request := commandai.Request{
		Env: d.Env, Engine: c.Engine, Billing: d.Billing, Growth: d.Growth,
		Delivery: &ast.Delivery{Send: d.Chat, Execute: sender, Activity: d.Activity, Log: d.Env.Log, Clock: d.Env.Clock},
		Account:  streamer, Username: cmp.Or(c.Exec.UserDisplayName, c.Exec.UserLogin, "unknown user"),
		Level: c.Exec.UserLevel, Prompt: prompt, Emotes: func() []string { return channelEmotes(c, d) },
	}
	return request.Execute(c.Ctx), nil
}

func channelEmotes(c *ast.Call, d Deps) []string {
	client, err := cache(c, d)
	if err != nil {
		return nil
	}
	id := c.Exec.BroadcasterID
	key := "twitch:" + id + ":ai:emotes"
	var names []string
	if raw, err := client.Get(c.Ctx, key).Bytes(); err == nil {
		if json.Unmarshal(raw, &names) != nil {
			return nil
		}
		return names
	}
	catalog := activity.EmoteCatalogs(d.Env, activity.AppHelix(d.Twitch))
	for _, emote := range catalog(c.Ctx, id).Emotes {
		names = append(names, emote.Name)
	}
	if len(names) == 0 {
		result := twitchRequest(c, d, twitch.RoleApp, "GET", "chat/emotes/global", nil, nil)
		for _, row := range result.data {
			if name := doc.String(row, "name"); name != "" {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	names = names[:min(40, len(names))]
	raw, _ := doc.Marshal(names)
	if client.Set(c.Ctx, key, raw, time.Hour).Err() != nil {
		return nil
	}
	return names
}
