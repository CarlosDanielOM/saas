package functions

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type communityTestClock struct {
	now time.Time
}

func (c communityTestClock) Now() time.Time { return c.now }

func (c communityTestClock) After(time.Duration) <-chan time.Time {
	// Never fire: tests using the widget publisher wait for the fake publish
	// result without racing the timeout branch.
	return make(chan time.Time)
}

func (c communityTestClock) Sleep(ctx context.Context, _ time.Duration) error {
	return ctx.Err()
}

type communityTestMongo struct {
	err    error
	caller string
	calls  int
}

func (m *communityTestMongo) Database(_ context.Context, caller string) (*mongo.Database, error) {
	m.calls++
	m.caller = caller
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

type communityTestEvalCall struct {
	script string
	keys   []string
	args   []string
}

type communityTestRedis struct {
	redis.UniversalClient

	mu        sync.Mutex
	seen      map[string]bool
	setnxKeys []string
	evals     []communityTestEvalCall
	published []string
	topics    []string
	evalReply func(script string, keys []string, args []string) int64
	zcard     int64
	zcardKeys []string
}

func communityTestNewRedis() *communityTestRedis {
	return &communityTestRedis{seen: make(map[string]bool)}
}

func (r *communityTestRedis) SetNX(_ context.Context, key string, _ interface{}, _ time.Duration) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setnxKeys = append(r.setnxKeys, key)
	if r.seen[key] {
		return redis.NewBoolResult(false, nil)
	}
	r.seen[key] = true
	return redis.NewBoolResult(true, nil)
}

func (r *communityTestRedis) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	r.mu.Lock()
	argsText := make([]string, len(args))
	for index, arg := range args {
		argsText[index] = fmt.Sprint(arg)
	}
	r.evals = append(r.evals, communityTestEvalCall{script: script, keys: append([]string(nil), keys...), args: argsText})
	reply := int64(1)
	if r.evalReply != nil {
		reply = r.evalReply(script, keys, argsText)
	}
	r.mu.Unlock()
	cmd := redis.NewCmd(ctx)
	cmd.SetVal(reply)
	return cmd
}

func (r *communityTestRedis) Publish(ctx context.Context, channel string, message interface{}) *redis.IntCmd {
	r.mu.Lock()
	r.topics = append(r.topics, channel)
	if raw, ok := message.([]byte); ok {
		r.published = append(r.published, string(raw))
	} else {
		r.published = append(r.published, fmt.Sprint(message))
	}
	value := int64(1)
	r.mu.Unlock()
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(value)
	return cmd
}

func (r *communityTestRedis) ZCard(ctx context.Context, key string) *redis.IntCmd {
	r.mu.Lock()
	r.zcardKeys = append(r.zcardKeys, key)
	value := r.zcard
	r.mu.Unlock()
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(value)
	return cmd
}

type communityTestCache struct {
	mu     sync.Mutex
	client redis.UniversalClient
	err    error
	caller []string
}

func (c *communityTestCache) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.caller = append(c.caller, caller)
	if c.err != nil {
		return nil, c.err
	}
	return c.client, nil
}

func communityTestEnv(cache platform.Cache) *platform.Env {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	return &platform.Env{Cache: cache, Clock: communityTestClock{now: now}}
}

func communityTestEffect(channel, originKind, originID, occurredAt, userID, displayName string, badgeIDs ...string) *ast.EffectContext {
	input := ast.TwitchEffectInput{
		ChannelID: channel,
		Origin:    ast.EffectOrigin{Kind: originKind, ID: originID, OccurredAt: occurredAt},
		Actor:     ast.EffectActor{UserID: userID, DisplayName: displayName},
	}
	if originKind == "chat-command" {
		badges := make([]ast.EffectBadge, 0, len(badgeIDs))
		for _, id := range badgeIDs {
			badges = append(badges, ast.EffectBadge{SetID: id, ID: "1", Info: ""})
		}
		input.Actor.Chat = &ast.EffectChat{
			Login:   "viewer",
			Message: "!cmd",
			Badges:  badges,
		}
	}
	effect := ast.NewTwitchEffectContext(input)
	if effect == nil {
		panic("communityTestEffect: invalid effect input")
	}
	scoped := ast.ScopeEffect(effect, channel, "command:cmd")
	if scoped == nil {
		panic("communityTestEffect: scope failed")
	}
	return scoped
}

func communityTestEventEffect(channel, originID string) *ast.EffectContext {
	effect := ast.NewTwitchEffectContext(ast.TwitchEffectInput{
		ChannelID: channel,
		Origin:    ast.EffectOrigin{Kind: "twitch-event", ID: originID, OccurredAt: "2026-12-17T11:59:00.000Z"},
		Actor:     ast.EffectActor{UserID: "77", DisplayName: "Eventer"},
	})
	if effect == nil {
		panic("communityTestEventEffect: invalid effect input")
	}
	scoped := ast.ScopeEffect(effect, channel, "eventsub:cfg1:channel.bits.use")
	if scoped == nil {
		panic("communityTestEventEffect: scope failed")
	}
	return scoped
}

func communityTestContext(channel string) *ast.Context {
	ctx := ast.NewContext()
	ctx.BroadcasterID = channel
	ctx.Platform = "twitch"
	ctx.EnforceFunctionPermissions = false
	ctx.Authorization = &ast.Authorization{
		Origin:   "authored",
		Identity: &ast.UserIdentity{Level: 10, Tags: []string{"broadcaster"}},
	}
	ctx.ScopeType = "command"
	ctx.ScopeName = "cmd"
	ctx.CommandName = "cmd"
	ctx.CommandID = "command-1"
	ctx.UserID = "42"
	ctx.UserLogin = "viewer"
	ctx.UserDisplayName = "Viewer"
	return ctx
}

func communityTestMongoErrorEnv(err error) *platform.Env {
	return &platform.Env{Mongo: &communityTestMongo{err: err}}
}
