package widgets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	WIDGET_FEED_CHANNEL    = "widget-feed"
	SIGNAL_VALUE_LIMIT     = 500
	SIGNAL_TARGET_LIMIT    = 80
	SIGNAL_PER_CHANNEL     = 30
	SIGNAL_WINDOW_SECONDS  = 10
	SIGNAL_SKIPPED_SECONDS = 600
	SIGNAL_SEEN_SECONDS    = 86_400
	SIGNAL_RATE_KEY_PREFIX = "widget-signal:rate:"
	SIGNAL_SEEN_KEY_PREFIX = "widget-signal:seen:"
	SIGNAL_SKIP_KEY_PREFIX = "widget-signal:skipped:"
)

const signalCountScript = "local c = redis.call('INCR', KEYS[1]) if c == 1 or redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], ARGV[1]) end return c"

// SignalRoles are the verified Twitch chat roles reported with a signal.
type SignalRoles struct {
	Broadcaster bool `json:"broadcaster"`
	Moderator   bool `json:"moderator"`
	VIP         bool `json:"vip"`
	Subscriber  bool `json:"subscriber"`
}

// SignalUser is the sender identity resolved from verified Twitch ingress.
type SignalUser struct {
	ID    string      `json:"id"`
	Login string      `json:"login"`
	Name  string      `json:"name"`
	Roles SignalRoles `json:"roles"`
}

// SignalSource identifies how the signal was produced.
type SignalSource struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Signal is the portable DimaSignal wire payload.
type Signal struct {
	ID     string       `json:"id"`
	Name   string       `json:"name"`
	Value  string       `json:"value"`
	JSON   any          `json:"json"`
	Args   []string     `json:"args"`
	At     int64        `json:"at"`
	User   *SignalUser  `json:"user"`
	Source SignalSource `json:"source"`
	Target *string      `json:"target"`
}

// SignalActor is the verified sender fields from Twitch provenance. Chat fields
// are only present for chat-command origins with valid signed chat data.
type SignalActor struct {
	UserID      string
	DisplayName string
	HasChat     bool
	ChatLogin   string
	BadgeSetIDs []string
}

// SignalUserFromActor mirrors signalUser(actor, channel) from
// ast_parser/functions/widget.functions.ts.
func SignalUserFromActor(channel string, actor SignalActor) *SignalUser {
	if !actor.HasChat {
		if actor.UserID == "" || actor.UserID == channel {
			return nil
		}
		return &SignalUser{
			ID:    actor.UserID,
			Login: strings.ToLower(actor.DisplayName),
			Name:  actor.DisplayName,
			Roles: SignalRoles{},
		}
	}
	login := actor.ChatLogin
	if login == "" {
		login = strings.ToLower(actor.DisplayName)
	}
	hasBadge := func(target string) bool {
		for _, badge := range actor.BadgeSetIDs {
			if badge == target {
				return true
			}
		}
		return false
	}
	return &SignalUser{
		ID:    actor.UserID,
		Login: login,
		Name:  actor.DisplayName,
		Roles: SignalRoles{
			Broadcaster: actor.UserID == channel,
			Moderator:   hasBadge("moderator") || hasBadge("lead_moderator"),
			VIP:         hasBadge("vip"),
			Subscriber:  hasBadge("subscriber") || hasBadge("founder"),
		},
	}
}

// SignalJSON mirrors signalJson(value): JSON numbers, booleans, arrays and
// objects only; plain text and non-finite numbers stay text (nil).
func SignalJSON(value string) any {
	text := wire.TrimSpace(value)
	if text == "" {
		return nil
	}
	first := text[0]
	startsJSON := first == '-' || (first >= '0' && first <= '9') || first == '[' || first == '{'
	if !startsJSON && text != "true" && text != "false" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil
	}
	switch typed := parsed.(type) {
	case float64:
		if typed != typed || typed > 1.7976931348623157e308 || typed < -1.7976931348623157e308 {
			return nil
		}
		return typed
	case bool:
		return typed
	case map[string]any:
		if typed == nil {
			return nil
		}
		return typed
	case []any:
		if typed == nil {
			return nil
		}
		return typed
	default:
		return nil
	}
}

// BuildSignalInput carries the fields used to construct a Signal.
type BuildSignalInput struct {
	Name   string
	Value  string
	User   *SignalUser
	Source SignalSource
	Target *string
	ID     string
	At     *int64
}

// BuildSignal mirrors buildSignal(input).
func BuildSignal(input BuildSignalInput) Signal {
	value := wire.TrimSpace(input.Value)
	id := input.ID
	if id == "" {
		id = defaultRandom.UUID()
	}
	at := time.Now().UnixMilli()
	if input.At != nil {
		at = *input.At
	}
	args := []string{}
	if value != "" {
		args = strings.Fields(value)
	}
	var target *string
	if input.Target != nil {
		copied := *input.Target
		target = &copied
	}
	return Signal{
		ID:     id,
		Name:   input.Name,
		Value:  value,
		JSON:   SignalJSON(value),
		Args:   args,
		At:     at,
		User:   input.User,
		Source: input.Source,
		Target: target,
	}
}

func validSignalName(name string) bool {
	if len(name) < 1 || len(name) > 40 {
		return false
	}
	for index := 0; index < len(name); index++ {
		c := name[index]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

// SignalError mirrors signalError(name, value, target). Lengths count native
// UTF-8 runes rather than UTF-16 code units. An empty string means valid.
func SignalError(name, value string, target *string) string {
	if !validSignalName(name) {
		return "invalid_widget_signal_name"
	}
	if doc.RuneLen(value) > SIGNAL_VALUE_LIMIT {
		return "widget_signal_too_long"
	}
	if target != nil {
		if wire.TrimSpace(*target) == "" || doc.RuneLen(*target) > SIGNAL_TARGET_LIMIT {
			return "invalid_widget_signal_target"
		}
	}
	return ""
}

// signalOps is the narrow cache/pubsub surface used by signal admission.
type signalOps interface {
	CountWithExpiry(ctx context.Context, key string, seconds int) (int64, error)
	SetSeen(ctx context.Context, key string, ttlSeconds int) (bool, error)
	PublishJSON(ctx context.Context, topic string, payload []byte) error
}

type signalRedisOps struct {
	env *platform.Env
}

func (o *signalRedisOps) client(ctx context.Context) (goredis.UniversalClient, error) {
	if o == nil || o.env == nil || o.env.Cache == nil {
		return nil, errors.New("widgets: cache client is not configured")
	}
	return o.env.Cache.Client(ctx, "WidgetSignals")
}

func (o *signalRedisOps) CountWithExpiry(ctx context.Context, key string, seconds int) (int64, error) {
	client, err := o.client(ctx)
	if err != nil {
		return 0, err
	}
	return client.Eval(ctx, signalCountScript, []string{key}, seconds).Int64()
}

func (o *signalRedisOps) SetSeen(ctx context.Context, key string, ttlSeconds int) (bool, error) {
	client, err := o.client(ctx)
	if err != nil {
		return false, err
	}
	return client.SetNX(ctx, key, "1", time.Duration(ttlSeconds)*time.Second).Result()
}

func (o *signalRedisOps) PublishJSON(ctx context.Context, topic string, payload []byte) error {
	client, err := o.client(ctx)
	if err != nil {
		return err
	}
	return client.Publish(ctx, topic, payload).Err()
}

type signalPublisherDeps struct {
	redis func(ctx context.Context) (signalOps, error)
	now   func() int64
}

type signalEnvelope struct {
	Channel   string `json:"channel"`
	Type      string `json:"type"`
	Data      Signal `json:"data"`
	Timestamp int64  `json:"timestamp"`
}

func encodeJSONNoEscape(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func createSignalPublisher(deps signalPublisherDeps) func(ctx context.Context, channel string, signal Signal, actionKey string) string {
	now := deps.now
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	return func(ctx context.Context, channel string, signal Signal, actionKey string) string {
		if ctx == nil {
			ctx = context.Background()
		}
		redis, err := deps.redis(ctx)
		if err != nil {
			return "failed"
		}
		if actionKey != "" {
			seen, err := redis.SetSeen(ctx, SIGNAL_SEEN_KEY_PREFIX+actionKey, SIGNAL_SEEN_SECONDS)
			if err != nil {
				return "failed"
			}
			if !seen {
				return "duplicate"
			}
		}
		count, err := redis.CountWithExpiry(ctx, SIGNAL_RATE_KEY_PREFIX+channel, SIGNAL_WINDOW_SECONDS)
		if err != nil {
			return "failed"
		}
		if count > SIGNAL_PER_CHANNEL {
			if _, err := redis.CountWithExpiry(ctx, SIGNAL_SKIP_KEY_PREFIX+channel, SIGNAL_SKIPPED_SECONDS); err != nil {
				return "failed"
			}
			return "limited"
		}
		payload, err := encodeJSONNoEscape(signalEnvelope{
			Channel:   channel,
			Type:      "signal",
			Data:      signal,
			Timestamp: now(),
		})
		if err != nil {
			return "failed"
		}
		if err := redis.PublishJSON(ctx, WIDGET_FEED_CHANNEL, payload); err != nil {
			return "failed"
		}
		return "sent"
	}
}

func publishSignalWithEnv(ctx context.Context, env *platform.Env, channel string, signal Signal, actionKey string) string {
	ops := &signalRedisOps{env: env}
	publisher := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return ops, nil },
		now:   func() int64 { return nowMillis(envClock(env)) },
	})
	return publisher(ctx, channel, signal, actionKey)
}

func countSkippedSignalWithEnv(ctx context.Context, env *platform.Env, channel string) {
	if ctx == nil {
		ctx = context.Background()
	}
	ops := &signalRedisOps{env: env}
	_, _ = ops.CountWithExpiry(ctx, SIGNAL_SKIP_KEY_PREFIX+channel, SIGNAL_SKIPPED_SECONDS)
}

// PublishSignal publishes one widget signal with the shared admission and
// deduplication rules. It never returns an error value; the result string is
// sent, duplicate, limited or failed.
func PublishSignal(ctx context.Context, env *platform.Env, channel string, signal Signal, actionKey string) string {
	return publishSignalWithEnv(ctx, env, channel, signal, actionKey)
}

// CountSkippedSignal increments the channel's skipped-signal counter for the
// next ten minutes, ignoring diagnostics errors like widgetSignals.countSkipped.
func CountSkippedSignal(ctx context.Context, env *platform.Env, channel string) {
	countSkippedSignalWithEnv(ctx, env, channel)
}

// SkippedSignals returns the channel's skipped-signal count, or 0 on error.
func SkippedSignals(ctx context.Context, env *platform.Env, channel string) int64 {
	if ctx == nil {
		ctx = context.Background()
	}
	if env == nil || env.Cache == nil {
		return 0
	}
	client, err := env.Cache.Client(ctx, "WidgetSignals")
	if err != nil {
		return 0
	}
	value, err := client.Get(ctx, SIGNAL_SKIP_KEY_PREFIX+channel).Result()
	if err != nil {
		return 0
	}
	var count int64
	for _, c := range value {
		if c < '0' || c > '9' {
			return 0
		}
		count = count*10 + int64(c-'0')
	}
	return count
}

func envClock(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}
