package functions

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type timerTestClock struct {
	now time.Time
}

func (c timerTestClock) Now() time.Time { return c.now }

func (c timerTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}

func (c timerTestClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

type timerTestRedis struct {
	redis.UniversalClient
	script  string
	keys    []string
	args    []interface{}
	reply   interface{}
	evalErr error
	calls   int
}

func (r *timerTestRedis) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	r.calls++
	r.script = script
	r.keys = append([]string(nil), keys...)
	r.args = append([]interface{}(nil), args...)
	cmd := redis.NewCmd(ctx)
	if r.reply != nil {
		cmd.SetVal(r.reply)
	}
	if r.evalErr != nil {
		cmd.SetErr(r.evalErr)
	}
	return cmd
}

type timerTestCache struct {
	client redis.UniversalClient
	err    error
}

func (c *timerTestCache) Client(context.Context, string) (redis.UniversalClient, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.client, nil
}

func timerTestContext() *ast.Context {
	ctx := ast.NewContext()
	ctx.BroadcasterID = "test"
	ctx.UserID = "viewer"
	ctx.UserLogin = "viewer_login"
	ctx.UserDisplayName = "Viewer"
	ctx.UserLevel = 1
	ctx.Platform = "twitch"
	ctx.ScopeType = "command"
	ctx.ScopeName = "cmd"
	ctx.CommandName = "cmd"
	return ctx
}

func evaluateTimerSource(t *testing.T, source string, ctx *ast.Context, registry *ast.Registry, env *platform.Env) ast.Value {
	t.Helper()
	parsed := ast.Parse(source)
	if parsed.Error != "" {
		t.Fatalf("Parse(%q) error = %q", source, parsed.Error)
	}
	value, err := ast.EvaluateNode(context.Background(), parsed.Ast, &ast.Call{Env: env, Context: ctx}, registry)
	if err != nil {
		t.Fatalf("EvaluateNode(%q) error = %v", source, err)
	}
	return value
}

func TestTimerLazyBodyAndDuration(t *testing.T) {
	ctx := context.Background()
	registry := ast.NewRegistry()
	effects := 0
	if err := registry.Register("timer.testaction", func(context.Context, *ast.Call, []ast.Value) (ast.Value, error) {
		effects++
		return "", nil
	}, ast.FunctionMeta{Description: "test action", Syntax: "timer.testaction", Category: "test", Examples: []string{"timer.testaction"}}); err != nil {
		t.Fatalf("register test action: %v", err)
	}

	c := timerTestContext()
	var captured ast.AstTimerJob
	var capturedPayload []byte
	c.TimerScheduler = func(_ context.Context, job ast.AstTimerJob, payload []byte) error {
		captured = job
		capturedPayload = append([]byte(nil), payload...)
		return nil
	}
	value := evaluateTimerSource(t, "$(timer 300 5 minutes over $(timer.testaction))", c, registry, nil)
	if value != "" {
		t.Fatalf("timer result = %#v, want empty", value)
	}
	if effects != 0 {
		t.Fatalf("timer body ran eagerly: effects=%d", effects)
	}
	if captured.Version != 1 || captured.Body == nil || captured.Context.BroadcasterID != "test" || captured.Context.TimerDepth != 1 {
		t.Fatalf("job = %+v", captured)
	}
	if len(capturedPayload) == 0 {
		t.Fatal("missing serialized payload")
	}
	bodyValue, err := ast.EvaluateNode(ctx, captured.Body, &ast.Call{Context: c}, registry)
	if err != nil {
		t.Fatalf("evaluate captured body: %v", err)
	}
	if bodyValue != "5 minutes over" || effects != 1 {
		t.Fatalf("body value = %#v effects=%d, want 5 minutes over / 1", bodyValue, effects)
	}

	// Duration expression is evaluated now; body remains lazy.
	c2 := timerTestContext()
	c2.Variables["seconds"] = "300"
	var dueAt int64
	clock := timerTestClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	c2.TimerScheduler = func(_ context.Context, job ast.AstTimerJob, _ []byte) error {
		dueAt = job.DueAt
		return nil
	}
	value = evaluateTimerSource(t, "$(timer %(seconds) \"Time is up!\")", c2, registry, &platform.Env{Clock: clock})
	if value != "" {
		t.Fatalf("computed duration result = %#v", value)
	}
	if dueAt != clock.Now().UnixMilli()+300000 {
		t.Fatalf("dueAt = %d, want now+300000", dueAt)
	}

	// Assignment duration expressions evaluate to "", mutate their variable,
	// then fail duration validation without scheduling; the mutation remains on
	// the caller's context as in the TypeScript baseline.
	c3 := timerTestContext()
	scheduled3 := false
	c3.TimerScheduler = func(_ context.Context, _ ast.AstTimerJob, _ []byte) error {
		scheduled3 = true
		return nil
	}
	value = evaluateTimerSource(t, "$(timer %(roll 7) hi)", c3, registry, nil)
	if ValueString(value) != "timer: seconds must be between 1 and 604800" {
		t.Fatalf("side effect duration result = %#v", value)
	}
	if scheduled3 {
		t.Fatal("assignment duration scheduled a timer")
	}
	if got := ValueString(c3.Variables["roll"]); got != "7" {
		t.Fatalf("duration side effect missing from context: %#v", c3.Variables)
	}
}

func TestTimerValidationFailuresDoNotSchedule(t *testing.T) {
	registry := ast.NewRegistry()
	cases := []string{
		"$(timer)",
		"$(timer 300)",
		"$(timer -1 hi)",
		"$(timer 0 hi)",
		"$(timer nope hi)",
		"$(timer 604801 hi)",
		"$(timer Infinity hi)",
	}
	for _, source := range cases {
		t.Run(source, func(t *testing.T) {
			c := timerTestContext()
			scheduled := false
			c.TimerScheduler = func(context.Context, ast.AstTimerJob, []byte) error {
				scheduled = true
				return nil
			}
			value := evaluateTimerSource(t, source, c, registry, nil)
			text := ValueString(value)
			if !strings.HasPrefix(text, "timer:") {
				t.Fatalf("%s = %q, want timer: error", source, text)
			}
			if scheduled {
				t.Fatalf("%s scheduled invalid timer", source)
			}
		})
	}

	for _, tc := range []struct {
		name string
		ctx  func() *ast.Context
		want string
	}{
		{
			name: "max depth",
			ctx: func() *ast.Context {
				c := timerTestContext()
				c.TimerDepth = ast.MaxTimerDepth
				return c
			},
			want: "timer: maximum nested timer depth reached",
		},
		{
			name: "missing channel",
			ctx: func() *ast.Context {
				c := timerTestContext()
				c.BroadcasterID = ""
				return c
			},
			want: "timer: requires a Twitch channel",
		},
		{
			name: "non twitch platform",
			ctx: func() *ast.Context {
				c := timerTestContext()
				c.Platform = "youtube"
				return c
			},
			want: "timer: requires a Twitch channel",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.ctx()
			c.TimerScheduler = func(context.Context, ast.AstTimerJob, []byte) error {
				t.Fatal("invalid timer scheduled")
				return nil
			}
			value := evaluateTimerSource(t, "$(timer 300 hi)", c, registry, nil)
			if ValueString(value) != tc.want {
				t.Fatalf("timer = %q, want %q", ValueString(value), tc.want)
			}
		})
	}
}

func TestTimerSnapshotExcludesEffectAuthorityAndPreservesContext(t *testing.T) {
	registry := ast.NewRegistry()
	c := timerTestContext()
	c.BroadcasterID = "123"
	c.UserPlan = ast.PlanPremium
	c.Count = 4
	c.Argument = "hello"
	c.EventData = map[string]any{"chatter_user_id": "viewer"}
	c.Authorization = &ast.Authorization{
		Origin:   "llm",
		Identity: &ast.UserIdentity{Level: 1, Tags: []string{"everyone"}},
	}
	c.Variables["name"] = "Original"
	c.Arrays["list"] = []string{"a", "b"}
	c.LoopVars["i"] = "3"
	c.VisitedCommands = map[string]struct{}{"123:other": {}}
	c.CommandRefDepth = 2
	c.CommandRefBudget = &ast.RefBudget{Remaining: 49}
	effect := ast.NewTwitchEffectContext(ast.TwitchEffectInput{
		ChannelID: "123",
		Origin:    ast.EffectOrigin{ID: "evt-1", Kind: "chat-command", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     ast.EffectActor{UserID: "viewer", DisplayName: "Viewer"},
	})
	if effect == nil {
		t.Fatal("failed to mint test effect context")
	}
	c.EffectContext = effect

	var job ast.AstTimerJob
	var payload []byte
	c.TimerScheduler = func(_ context.Context, scheduled ast.AstTimerJob, serialized []byte) error {
		job = scheduled
		payload = append([]byte(nil), serialized...)
		return nil
	}
	clock := timerTestClock{now: time.Date(2026, 1, 2, 3, 4, 5, 123_000_000, time.UTC)}
	value := evaluateTimerSource(t, "$(timer 300 hi)", c, registry, &platform.Env{Clock: clock})
	if value != "" {
		t.Fatalf("timer result = %#v", value)
	}
	if c.EffectContext != effect {
		t.Fatal("duration evaluation did not restore caller effect authority")
	}
	if job.DueAt != clock.Now().UnixMilli()+300000 {
		t.Fatalf("dueAt = %d", job.DueAt)
	}
	if job.ExpiresAt-job.DueAt != ast.TimerGraceMs {
		t.Fatalf("expiresAt-dueAt = %d, want %d", job.ExpiresAt-job.DueAt, ast.TimerGraceMs)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(job.ID) {
		t.Fatalf("job id = %q, want uuid v4", job.ID)
	}
	if job.Version != 1 {
		t.Fatalf("version = %d", job.Version)
	}
	snap := job.Context
	if snap.TimerDepth != 1 || !snap.EnforceFunctionPermissions || snap.UserPlan != ast.PlanPremium || snap.Count != 4 {
		t.Fatalf("snapshot identity fields = %+v", snap)
	}
	if snap.Authorization == nil || snap.Authorization.Origin != "llm" || snap.Authorization.Identity == nil || snap.Authorization.Identity.Level != 1 {
		t.Fatalf("snapshot authorization = %+v", snap.Authorization)
	}
	if snap.CommandRefDepth == nil || *snap.CommandRefDepth != 2 || snap.CommandRefBudget.Remaining != 49 {
		t.Fatalf("snapshot ref state = depth %v budget %+v", snap.CommandRefDepth, snap.CommandRefBudget)
	}
	if len(snap.VisitedCommands) != 1 || snap.VisitedCommands[0] != "123:other" {
		t.Fatalf("snapshot visited = %#v", snap.VisitedCommands)
	}
	if len(snap.Variables) != 1 || snap.Variables[0][0] != "name" || snap.Variables[0][1] != "Original" {
		t.Fatalf("snapshot variables = %#v", snap.Variables)
	}
	if len(snap.Arrays) != 1 || snap.Arrays[0][0] != "list" {
		t.Fatalf("snapshot arrays = %#v", snap.Arrays)
	}
	if len(snap.LoopVars) != 1 || snap.LoopVars[0][0] != "i" || snap.LoopVars[0][1] != "3" {
		t.Fatalf("snapshot loopVars = %#v", snap.LoopVars)
	}
	if strings.Contains(string(payload), "effectContext") || strings.Contains(string(payload), "saveUserVariable") {
		t.Fatalf("serialized timer leaked callbacks or effect authority: %s", payload)
	}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("payload JSON invalid: %v", err)
	}
	if raw["version"].(float64) != 1 || raw["id"] != job.ID {
		t.Fatalf("payload envelope = %#v", raw)
	}
	contextRaw, ok := raw["context"].(map[string]any)
	if !ok {
		t.Fatalf("payload context = %#v", raw["context"])
	}
	if _, exists := contextRaw["effectContext"]; exists {
		t.Fatal("payload context includes effectContext key")
	}
	if contextRaw["broadcasterId"] != "123" || contextRaw["timerDepth"].(float64) != 1 {
		t.Fatalf("payload context = %#v", contextRaw)
	}
	bodyRaw, ok := raw["body"].(map[string]any)
	if !ok || bodyRaw["type"] != "root" {
		t.Fatalf("payload body = %#v", raw["body"])
	}
}

func TestTimerClearsLiveAuthorityDuringDurationEvaluation(t *testing.T) {
	registry := ast.NewRegistry()
	c := timerTestContext()
	c.BroadcasterID = "123"
	effect := ast.NewTwitchEffectContext(ast.TwitchEffectInput{
		ChannelID: "123",
		Origin:    ast.EffectOrigin{ID: "evt-1", Kind: "chat-command", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     ast.EffectActor{UserID: "viewer", DisplayName: "Viewer"},
	})
	c.EffectContext = effect
	probeCalls := 0
	probeHadEffect := true
	if err := registry.Register("timer.probe", func(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
		probeCalls++
		probeHadEffect = call.Context.EffectContext != nil
		return "300", nil
	}, ast.FunctionMeta{Description: "probe", Syntax: "timer.probe", Category: "test", Examples: []string{"timer.probe"}}); err != nil {
		t.Fatalf("register probe: %v", err)
	}
	scheduled := false
	c.TimerScheduler = func(context.Context, ast.AstTimerJob, []byte) error {
		scheduled = true
		return nil
	}
	value := evaluateTimerSource(t, "$(timer $(timer.probe) hi)", c, registry, nil)
	if value != "" || !scheduled {
		t.Fatalf("timer = %#v scheduled=%v", value, scheduled)
	}
	if probeCalls != 1 || probeHadEffect {
		t.Fatalf("duration evaluated with effect authority: calls=%d hadEffect=%v", probeCalls, probeHadEffect)
	}
	if c.EffectContext != effect {
		t.Fatal("timer effect context not restored after duration evaluation")
	}
}

func TestTimerCapacityAndPayloadErrorsReturnBaselineString(t *testing.T) {
	registry := ast.NewRegistry()
	for _, tc := range []struct {
		name string
		ctx  func() *ast.Context
	}{
		{
			name: "scheduler error",
			ctx: func() *ast.Context {
				c := timerTestContext()
				c.TimerScheduler = func(context.Context, ast.AstTimerJob, []byte) error {
					return errors.New("Pending timer limit reached")
				}
				return c
			},
		},
		{
			name: "oversized payload",
			ctx: func() *ast.Context {
				c := timerTestContext()
				c.Variables["big"] = strings.Repeat("x", 64*1024)
				c.TimerScheduler = func(context.Context, ast.AstTimerJob, []byte) error {
					return nil
				}
				return c
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.ctx()
			value := evaluateTimerSource(t, "$(timer 300 hi)", c, registry, nil)
			if ValueString(value) != "timer: could not schedule timer" {
				t.Fatalf("timer = %q, want could not schedule", ValueString(value))
			}
		})
	}
}

func TestTimerRedisEnqueueContract(t *testing.T) {
	registry := ast.NewRegistry()
	now := time.Date(2026, 2, 3, 4, 5, 6, 700_000_000, time.UTC)
	clock := timerTestClock{now: now}

	reply := &timerTestRedis{reply: int64(1)}
	c := timerTestContext()
	c.BroadcasterID = "998701"
	c.TimerScheduler = nil
	env := &platform.Env{Clock: clock, Cache: &timerTestCache{client: reply}}
	value := evaluateTimerSource(t, "$(timer 300 5 minutes over)", c, registry, env)
	if value != "" {
		t.Fatalf("timer redis result = %#v", value)
	}
	if reply.calls != 1 {
		t.Fatalf("eval calls = %d, want 1", reply.calls)
	}
	if !strings.Contains(reply.script, "ZREMRANGEBYSCORE") || !strings.Contains(reply.script, "PXAT") || !strings.Contains(reply.script, "ZCARD") || !strings.Contains(reply.script, "PEXPIREAT") {
		t.Fatalf("unexpected enqueue script: %s", reply.script)
	}
	if len(reply.keys) != 3 || !strings.HasPrefix(reply.keys[0], "ast:timers:job:") || reply.keys[1] != "ast:timers:pending" || reply.keys[2] != "ast:timers:channel:998701" {
		t.Fatalf("keys = %#v", reply.keys)
	}
	if len(reply.args) != 8 {
		t.Fatalf("args = %#v", reply.args)
	}
	jobID := ValueString(reply.args[1])
	if reply.keys[0] != "ast:timers:job:"+jobID {
		t.Fatalf("job key %q mismatches id %q", reply.keys[0], jobID)
	}
	dueAt := now.UnixMilli() + 300000
	if ValueString(reply.args[2]) != ValueString(dueAt) {
		t.Fatalf("dueAt arg = %v, want %d", reply.args[2], dueAt)
	}
	if ValueString(reply.args[3]) != ValueString(dueAt+ast.TimerGraceMs) {
		t.Fatalf("expiresAt arg = %v, want %d", reply.args[3], dueAt+ast.TimerGraceMs)
	}
	if ValueString(reply.args[4]) != ValueString(now.UnixMilli()) {
		t.Fatalf("now arg = %v, want %d", reply.args[4], now.UnixMilli())
	}
	if ValueString(reply.args[5]) != "600000" || ValueString(reply.args[6]) != "10000" || ValueString(reply.args[7]) != "100" {
		t.Fatalf("limit args = %#v", reply.args)
	}
	var payloadJob struct {
		Version int            `json:"version"`
		ID      string         `json:"id"`
		DueAt   int64          `json:"dueAt"`
		At      int64          `json:"expiresAt"`
		Body    map[string]any `json:"body"`
		Context map[string]any `json:"context"`
	}
	if err := json.Unmarshal([]byte(ValueString(reply.args[0])), &payloadJob); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	if payloadJob.Version != 1 || payloadJob.ID != jobID || payloadJob.DueAt != dueAt || payloadJob.At != dueAt+ast.TimerGraceMs {
		t.Fatalf("payload job = %+v", payloadJob)
	}
	if payloadJob.Body["type"] != "root" || payloadJob.Context["broadcasterId"] != "998701" {
		t.Fatalf("payload body/context = %#v / %#v", payloadJob.Body, payloadJob.Context)
	}

	// Capacity rejection (Lua returns 0) maps to the baseline scheduling string.
	rejected := &timerTestRedis{reply: int64(0)}
	c2 := timerTestContext()
	env2 := &platform.Env{Clock: clock, Cache: &timerTestCache{client: rejected}}
	if got := ValueString(evaluateTimerSource(t, "$(timer 300 hi)", c2, registry, env2)); got != "timer: could not schedule timer" {
		t.Fatalf("rejected timer = %q", got)
	}
	// Cache client error also returns the baseline string.
	c3 := timerTestContext()
	env3 := &platform.Env{Clock: clock, Cache: &timerTestCache{err: errors.New("cache offline")}}
	if got := ValueString(evaluateTimerSource(t, "$(timer 300 hi)", c3, registry, env3)); got != "timer: could not schedule timer" {
		t.Fatalf("cache error timer = %q", got)
	}
}
