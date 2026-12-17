package ast

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"time"

	"dimacron/internal/platform"
)

const (
	// TimerGraceMs is how long an overdue timer may still run after dueAt.
	TimerGraceMs int64 = 10 * 60 * 1000
	// MaxTimerSeconds is the maximum delay accepted by $(timer ...).
	MaxTimerSeconds = 7 * 24 * 60 * 60
	// MaxTimerDepth is the maximum nested timer depth.
	MaxTimerDepth = 5
)

const (
	astTimerIndex       = "ast:timers:pending"
	astTimerJobPrefix   = "ast:timers:job:"
	astTimerChannelPref = "ast:timers:channel:"
	maxChannelTimers    = 100
	maxPendingTimers    = 10000
	maxTimerJobBytes    = 64 * 1024
)

const astTimerEnqueueScript = `
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', ARGV[5] - ARGV[6])
redis.call('ZREMRANGEBYSCORE', KEYS[3], '-inf', ARGV[5])
if redis.call('ZCARD', KEYS[2]) >= tonumber(ARGV[7]) or redis.call('ZCARD', KEYS[3]) >= tonumber(ARGV[8]) then return 0 end
redis.call('SET', KEYS[1], ARGV[1], 'PXAT', ARGV[4])
redis.call('ZADD', KEYS[2], ARGV[3], ARGV[2])
redis.call('ZADD', KEYS[3], ARGV[4], ARGV[2])
redis.call('PEXPIREAT', KEYS[3], redis.call('ZRANGE', KEYS[3], -1, -1, 'WITHSCORES')[2])
return 1`

// TimerContext is the serializable context snapshot stored with a timer job.
// Callbacks and live effect authority are deliberately absent.
type TimerContext struct {
	BroadcasterID              string         `json:"broadcasterId"`
	UserID                     string         `json:"userId"`
	UserLogin                  string         `json:"userLogin"`
	UserDisplayName            string         `json:"userDisplayName"`
	UserPlan                   Plan           `json:"userPlan"`
	UserLevel                  int            `json:"userLevel"`
	EnforceFunctionPermissions bool           `json:"enforceFunctionPermissions"`
	Authorization              *Authorization `json:"authorization,omitempty"`
	Argument                   string         `json:"argument"`
	Count                      int            `json:"count"`
	EventData                  map[string]any `json:"eventData,omitempty"`
	EventsubData               map[string]any `json:"eventsubData,omitempty"`
	ExtraContext               map[string]any `json:"extraContext,omitempty"`
	Platform                   string         `json:"platform"`
	ScopeType                  string         `json:"scopeType"`
	ScopeName                  string         `json:"scopeName"`
	ScopeAliases               []string       `json:"scopeAliases"`
	CommandName                string         `json:"commandName"`
	CommandID                  string         `json:"commandId"`
	CommandRefBudget           RefBudget      `json:"commandRefBudget"`
	CommandRefDepth            *int           `json:"commandRefDepth,omitempty"`
	VisitedCommands            []string       `json:"visitedCommands"`
	CommandResponses           []string       `json:"commandResponses"`
	Variables                  [][]any        `json:"variables"`
	Arrays                     [][]any        `json:"arrays"`
	LoopVars                   [][]any        `json:"loopVars"`
	TimerDepth                 int            `json:"timerDepth"`
}

// AstTimerJob is the version-1 timer payload stored in cache for the bot
// scheduler.
type AstTimerJob struct {
	Version   int          `json:"version"`
	ID        string       `json:"id"`
	DueAt     int64        `json:"dueAt"`
	ExpiresAt int64        `json:"expiresAt"`
	Body      *RootNode    `json:"body"`
	Context   TimerContext `json:"context"`
}

// TimerScheduler lets tests inject an offline timer queue. Production uses
// the Redis scheduler below.
type TimerScheduler func(ctx context.Context, job AstTimerJob, payload []byte) error

// SnapshotTimerContext mirrors timer.ts snapshotTimerContext.
func SnapshotTimerContext(context *Context) TimerContext {
	ensureContextMaps(context)
	variables := make([][]any, 0, len(context.Variables))
	varKeys := make([]string, 0, len(context.Variables))
	for key := range context.Variables {
		varKeys = append(varKeys, key)
	}
	sort.Strings(varKeys)
	for _, key := range varKeys {
		variables = append(variables, []any{key, context.Variables[key]})
	}
	arrays := make([][]any, 0, len(context.Arrays))
	arrayKeys := make([]string, 0, len(context.Arrays))
	for key := range context.Arrays {
		arrayKeys = append(arrayKeys, key)
	}
	sort.Strings(arrayKeys)
	for _, key := range arrayKeys {
		arrays = append(arrays, []any{key, context.Arrays[key]})
	}
	loopVars := make([][]any, 0, len(context.LoopVars))
	loopKeys := make([]string, 0, len(context.LoopVars))
	for key := range context.LoopVars {
		loopKeys = append(loopKeys, key)
	}
	sort.Strings(loopKeys)
	for _, key := range loopKeys {
		loopVars = append(loopVars, []any{key, context.LoopVars[key]})
	}
	visited := make([]string, 0, len(context.VisitedCommands))
	for key := range context.VisitedCommands {
		visited = append(visited, key)
	}
	sort.Strings(visited)
	budget := RefBudget{Remaining: 50}
	if context.CommandRefBudget != nil {
		budget = *context.CommandRefBudget
	}
	var refDepth *int
	if context.CommandRefDepth != 0 || context.VisitedCommands != nil {
		depth := context.CommandRefDepth
		refDepth = &depth
	}
	scopeAliases := make([]string, len(context.ScopeAliases))
	copy(scopeAliases, context.ScopeAliases)
	commandResponses := make([]string, len(context.CommandResponses))
	copy(commandResponses, context.CommandResponses)
	return TimerContext{
		BroadcasterID:              context.BroadcasterID,
		UserID:                     context.UserID,
		UserLogin:                  context.UserLogin,
		UserDisplayName:            context.UserDisplayName,
		UserPlan:                   context.UserPlan,
		UserLevel:                  context.UserLevel,
		EnforceFunctionPermissions: context.EnforceFunctionPermissions,
		Authorization:              context.Authorization,
		Argument:                   context.Argument,
		Count:                      context.Count,
		EventData:                  context.EventData,
		EventsubData:               context.EventsubData,
		ExtraContext:               context.ExtraContext,
		Platform:                   context.Platform,
		ScopeType:                  context.ScopeType,
		ScopeName:                  context.ScopeName,
		ScopeAliases:               scopeAliases,
		CommandName:                context.CommandName,
		CommandID:                  context.CommandID,
		CommandRefBudget:           budget,
		CommandRefDepth:            refDepth,
		VisitedCommands:            visited,
		CommandResponses:           commandResponses,
		Variables:                  variables,
		Arrays:                     arrays,
		LoopVars:                   loopVars,
		TimerDepth:                 context.TimerDepth + 1,
	}
}

func (r *evalRun) evaluateTimer(node *FunctionNode, context *Context) (Value, error) {
	fail := func(message string) (Value, error) {
		return "timer: " + message, nil
	}
	if len(node.Args) < 2 {
		return fail("usage: $(timer seconds message_and_actions)")
	}
	if context.TimerDepth >= MaxTimerDepth {
		return fail("maximum nested timer depth reached")
	}
	if context.BroadcasterID == "" || context.Platform != "twitch" {
		return fail("requires a Twitch channel")
	}
	body := &RootNode{Type: NodeRoot, Children: append([]Node(nil), node.Args[1:]...)}
	// A timer scheduled from the LLM AST_PARSER tool loses the tool context
	// when it fires. Block deferred AI-capable bodies at scheduling time while
	// leaving streamer-authored timers untouched.
	if IsAIToolExecutionContext(r.ctx) && (NodeContainsFunction(body, "ai") || NodeContainsCommandRef(body)) {
		return fail("ai is not available from the AI tool")
	}
	savedEffect := context.EffectContext
	context.EffectContext = nil
	durationValue, err := r.eval(node.Args[0], context)
	context.EffectContext = savedEffect
	if err != nil {
		return nil, err
	}
	// Assignment expressions evaluate to the baseline empty string, so they are
	// rejected as a timer duration even though they mutate their variable.
	seconds, ok := jsNumber(durationValue)
	if !ok && math.IsNaN(seconds) {
		return fail("seconds must be between 1 and " + strconv.Itoa(MaxTimerSeconds))
	}
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 1 || seconds > MaxTimerSeconds {
		return fail("seconds must be between 1 and " + strconv.Itoa(MaxTimerSeconds))
	}
	err = scheduleAstTimer(r.ctx, r.env, r.clock, seconds, body, context)
	if err != nil {
		return fail("could not schedule timer")
	}
	return "", nil
}

func scheduleAstTimer(ctx context.Context, env *platform.Env, clock platform.Clock, seconds float64, body *RootNode, context *Context) error {
	nowMs := time.Now().UnixMilli()
	if clock != nil {
		nowMs = clock.Now().UnixMilli()
	} else if env != nil && env.Clock != nil {
		nowMs = env.Clock.Now().UnixMilli()
	}
	delayMs := int64(math.Round(seconds * 1000))
	job := AstTimerJob{
		Version:   1,
		ID:        newUUID(),
		DueAt:     nowMs + delayMs,
		ExpiresAt: nowMs + delayMs + TimerGraceMs,
		Body:      body,
		Context:   SnapshotTimerContext(context),
	}
	payload, err := json.Marshal(job)
	if err != nil {
		return err
	}
	if len(payload) > maxTimerJobBytes {
		return errors.New("Timer context exceeds 64 KiB")
	}
	if context.TimerScheduler != nil {
		if err := context.TimerScheduler(ctx, job, payload); err != nil {
			return err
		}
		return nil
	}
	if env == nil || env.Cache == nil {
		return errors.New("ast: cache unavailable for AST timer")
	}
	client, err := env.Cache.Client(ctx, "AstTimer")
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("ast: cache client unavailable for AST timer")
	}
	keys := []string{
		astTimerJobPrefix + job.ID,
		astTimerIndex,
		astTimerChannelPref + context.BroadcasterID,
	}
	result, err := client.Eval(ctx, astTimerEnqueueScript, keys,
		string(payload),
		job.ID,
		strconv.FormatInt(job.DueAt, 10),
		strconv.FormatInt(job.ExpiresAt, 10),
		strconv.FormatInt(nowMs, 10),
		strconv.FormatInt(TimerGraceMs, 10),
		strconv.Itoa(maxPendingTimers),
		strconv.Itoa(maxChannelTimers),
	).Result()
	if err != nil {
		return err
	}
	accepted := false
	switch value := result.(type) {
	case int64:
		accepted = value == 1
	case int:
		accepted = value == 1
	case int32:
		accepted = value == 1
	case uint64:
		accepted = value == 1
	}
	if !accepted {
		return errors.New("Pending timer limit reached")
	}
	return nil
}
