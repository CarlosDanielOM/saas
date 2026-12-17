package raids

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"maps"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
)

// The Lua scripts are the atomic Redis contracts from follow_defense_queue.ts.
//
//go:embed marker.lua
var markerScript string

//go:embed projection.lua
var projectionScript string

type Projection struct {
	Changed bool
	State   M
	Token   string
}

func prefix(channel string) string { return "twitch:" + channel + ":follow-defense:" }

func cached(ctx context.Context, env *core.Env, channel, suffix string) (M, error) {
	cache, err := env.Redis.Client(ctx, "followDefense."+suffix)
	if err != nil {
		return nil, err
	}
	raw, err := cache.Get(ctx, prefix(channel)+suffix).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var row M
	if json.Unmarshal(raw, &row) != nil {
		return nil, nil
	}
	return row, nil
}

func GetRaidMarker(ctx context.Context, env *core.Env, channel string) (M, error) {
	marker, err := cached(ctx, env, channel, "raid")
	if err != nil || ms(marker["expiresAt"]) <= env.Clock.Now().UnixMilli() {
		return nil, err
	}
	return marker, nil
}

func GetFollowDefenseStatus(ctx context.Context, env *core.Env, channel string) (M, error) {
	return cached(ctx, env, channel, "state")
}

func storeMarker(ctx context.Context, env *core.Env, marker M) error {
	exp := ms(marker["expiresAt"])
	if exp <= env.Clock.Now().UnixMilli() {
		return nil
	}
	cache, err := env.Redis.Client(ctx, "applyDurableFollowDefenseRaidMarker")
	if err != nil {
		return err
	}
	raw, err := doc.Marshal(marker)
	if err != nil {
		return err
	}
	return cache.Eval(ctx, markerScript, []string{prefix(str(marker["channelID"])) + "raid"}, raw, ms(marker["createdAt"]), exp, marker["eventID"]).Err()
}

func projectionArgs(channel string, m M) ([]any, error) {
	kind := str(m["type"])
	var body string
	var deadline int64
	preserve := "0"
	switch kind {
	case "", "repair":
		kind = "repair"
	case "reset":
		body = str(m["token"])
	case "transition", "refresh", "manual", "raid", "session_attack":
		state := maps.Clone(doc.Map(m["state"]))
		if state == nil {
			return nil, errors.New("missing follow defense state")
		}
		if kind != "refresh" {
			state["version"] = doc.NewUUID()
		}
		if kind == "refresh" || kind == "transition" {
			deadline = ms(m["moderationExpiresAt"])
		}
		if kind == "manual" && m["preserveExpiry"] == true {
			preserve = "1"
		}
		raw, err := doc.Marshal(state)
		if err != nil {
			return nil, err
		}
		body = string(raw)
	default:
		return nil, errors.New("unknown follow defense mutation")
	}
	return []any{channel, kind, body, deadline, preserve}, nil
}

func ProjectFollowDefenseState(ctx context.Context, env *core.Env, channel string, mutation M) (Projection, error) {
	var out Projection
	args, err := projectionArgs(channel, mutation)
	if err != nil {
		return out, err
	}
	cache, err := env.Redis.Client(ctx, "followDefense.projectState")
	if err != nil {
		return out, err
	}
	p := prefix(channel)
	keys := []string{p + "state", "twitch:follow-defense:active-channels", p + "tracked", p + "raid-projection", p + "summary"}
	result, err := cache.Eval(ctx, projectionScript, keys, args...).Slice()
	if err != nil {
		return out, err
	}
	if len(result) != 2 {
		return out, errors.New("invalid follow defense projection result")
	}
	out.Changed = result[0] == int64(1)
	out.Token = str(result[1])
	if out.Token != "" {
		err = json.Unmarshal([]byte(out.Token), &out.State)
	}
	return out, err
}
