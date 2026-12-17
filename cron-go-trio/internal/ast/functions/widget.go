package functions

import (
	"context"
	"math"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func registerWidget(r *ast.Registry, d Deps) error {
	common := ast.Metadata{Category: "overlay", PlanTier: ast.PlanFree, Surfaces: []ast.Surface{ast.SurfaceAuthoring},
		Keywords: []string{"widget", "custom widget", "overlay", "overlay studio", "signal", "señal", "widget personalizado", "mascota", "pet", "comando"}}
	const where = "Works in Twitch chat commands, keywords and event actions (not timers, channel-point rewards or AI requests). Widgets receive it when their widget.json uses \"signals\". Silent in chat."
	common.Description = "Sends a named signal with an optional value to the channel's Overlay Studio custom widgets; the widget's code decides what it does (a pet eats, a wheel spins, colours change). " + where + " Names: letters, digits and _ (max 40); value up to 500 characters."
	common.Syntax = "widget.signal name value"
	common.Examples = []string{"widget.signal hype", "widget.signal feed &p1", "widget.signal theme night"}
	send := func(c *ast.Call, id ast.EffectAction, limit bool, data bson.M) {
		client, err := d.Env.Redis.Client(c.Ctx, "WidgetSignals")
		if err != nil {
			return
		}
		widgetPublish(c.Ctx, client, c.Exec.BroadcasterID, id.ActionKey, limit, data, func() int64 { return d.Env.Clock.Now().UnixMilli() })
	}
	if err := r.Register("widget.signal", widgetSignal(false, send), &common); err != nil {
		return err
	}
	common.Description = "Like widget.signal, but only custom widget layers with this name react (quote names with spaces; published names count). " + where
	common.Syntax = "widget.signal.to \"layer name\" name value"
	common.Examples = []string{"widget.signal.to \"Chat box\" focus on", "widget.signal.to Wheel spin"}
	return r.Register("widget.signal.to", widgetSignal(true, send), &common)
}

var widgetName = regexp.MustCompile("^[a-z0-9_]{1,40}$")
var widgetNamePart = regexp.MustCompile("^[a-zA-Z0-9_]")

func widgetSignal(targeted bool, send func(*ast.Call, ast.EffectAction, bool, bson.M)) ast.Handler {
	return func(c *ast.Call) (ast.Value, error) {
		ec := c.Exec
		const denied = "Error: widget_signal_context_required"
		if !ec.SkipFunctionPermissions || ec.Authorization == nil || ec.Authorization.Origin != "authored" || ec.TimerDepth > 0 || ec.Platform != "twitch" {
			return denied, nil
		}
		i := 0
		var target any
		if targeted {
			target = ast.Trim(c.Arg(0))
			i++
		}
		name := ast.Lower(ast.Trim(c.Arg(i)))
		if !widgetName.MatchString(name) || c.Arg(i+1) == "." && widgetNamePart.MatchString(c.Arg(i+2)) {
			return "Error: invalid_widget_signal_name", nil
		}
		value := ast.Trim(join(c, i+1))
		if doc.RuneCount(value) > 500 {
			return "Error: widget_signal_too_long", nil
		}
		if targeted && (target == "" || doc.RuneCount(doc.String(target)) > 80) {
			return "Error: invalid_widget_signal_target", nil
		}
		action, ok, limit := ec.Effect.NextWidgetSignal(ec.BroadcasterID)
		if limit {
			send(c, action, true, nil)
			return "", nil
		}
		if !ok {
			return denied, nil
		}
		kind := "event"
		keyword := strings.HasPrefix(ec.ScopeName, "keyword:")
		if action.Origin.Kind == ast.OriginChatCommand {
			kind = "command"
			if keyword {
				kind = "keyword"
			}
		}
		source := ec.CommandName
		if source == "" {
			source = ec.ScopeName
		}
		if keyword {
			source = ""
			if len(ec.ScopeAliases) > 0 {
				source = ec.ScopeAliases[0]
			}
		}
		args := strings.FieldsFunc(value, doc.IsJSSpace)
		if args == nil {
			args = []string{}
		}
		data := bson.M{"id": doc.NewUUID(), "name": name, "value": value, "json": widgetJSON(value), "args": args,
			"user": widgetUser(action.Actor, ec.BroadcasterID), "source": bson.M{"kind": kind, "name": doc.LimitRunes(source, 80)}, "target": target}
		send(c, action, false, data)
		return "", nil
	}
}

func widgetJSON(value string) any {
	v, err := doc.Parse([]byte(value))
	if err != nil {
		return nil
	}
	switch n := v.(type) {
	case bool, bson.D, []any:
		return v
	case float64:
		if !math.IsInf(n, 0) && !math.IsNaN(n) {
			return n
		}
	}
	return nil
}

// An anonymous event carries the channel ID as a fallback actor. Only
// verified chat badges can confer roles, regardless of authored authority.
func widgetUser(actor ast.EffectActor, channel string) any {
	roles := bson.M{"broadcaster": false, "moderator": false, "vip": false, "subscriber": false}
	login := ast.Lower(actor.DisplayName)
	if chat := actor.Chat; chat != nil {
		login = chat.Login
		roles["broadcaster"] = actor.UserID == channel
		for _, b := range chat.Badges {
			switch b.SetID {
			case "moderator", "lead_moderator":
				roles["moderator"] = true
			case "vip":
				roles["vip"] = true
			case "subscriber", "founder":
				roles["subscriber"] = true
			}
		}
	} else if actor.UserID == "" || actor.UserID == channel {
		return nil
	}
	return bson.M{"id": actor.UserID, "login": login, "name": actor.DisplayName, "roles": roles}
}

type widgetRedis interface {
	SetNX(context.Context, string, any, time.Duration) *redis.BoolCmd
	Eval(context.Context, string, []string, ...any) *redis.Cmd
	Publish(context.Context, string, any) *redis.IntCmd
}

const widgetCountScript = "local c = redis.call('INCR', KEYS[1]) if c == 1 or redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], ARGV[1]) end return c"

// The receipt precedes admission. A dropped or ambiguous publish still
// consumes its action, and a cache failure never aborts a chat render.
func widgetPublish(ctx context.Context, r widgetRedis, channel, key string, limit bool, data bson.M, now func() int64) {
	count := func(prefix string, ttl int) (int64, error) {
		return r.Eval(ctx, widgetCountScript, []string{"widget-signal:" + prefix + ":" + channel}, ttl).Int64()
	}
	if limit {
		_, _ = count("skipped", 600)
		return
	}
	data["at"] = now()
	if key != "" {
		fresh, err := r.SetNX(ctx, "widget-signal:seen:"+key, "1", 24*time.Hour).Result()
		if err != nil || !fresh {
			return
		}
	}
	n, err := count("rate", 10)
	if err != nil {
		return
	}
	if n > 30 {
		_, _ = count("skipped", 600)
		return
	}
	msg, err := doc.MarshalString(bson.M{"channel": channel, "type": "signal", "data": data, "timestamp": now()})
	if err == nil {
		_ = r.Publish(ctx, "widget-feed", msg).Err()
	}
}
