package ast

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"
)

// Timer limits.
const (
	TimerGrace      = 10 * time.Minute
	MaxTimerSeconds = 7 * 24 * 60 * 60
	MaxTimerDepth   = 5
)

// KeyValue is one [key, value] pair of a snapshotted Map.
type KeyValue struct {
	Key   string
	Value Value
}

// MarshalJSON writes [key, value].
func (kv KeyValue) MarshalJSON() ([]byte, error) {
	return []byte("[" + StringifyJSON(kv.Key) + "," + StringifyJSON(kv.Value) + "]"), nil
}

// UnmarshalJSON reads [key, value].
func (kv *KeyValue) UnmarshalJSON(data []byte) error {
	var pair []json.RawMessage
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("ast: map entry needs 2 items, got %d", len(pair))
	}
	if err := json.Unmarshal(pair[0], &kv.Key); err != nil {
		return err
	}
	v, err := decodeRaw(pair[1])
	if err != nil {
		return err
	}
	kv.Value = v
	return nil
}

// RefBudgetJSON is the snapshotted reference budget.
type RefBudgetJSON struct {
	Remaining int `json:"remaining"`
}

// TimerContext is the data-only snapshot of a context for a delayed body.
// Callbacks, stores and effect authority never cross this boundary.
type TimerContext struct {
	BroadcasterID              string         `json:"broadcasterId"`
	UserID                     string         `json:"userId"`
	UserLogin                  string         `json:"userLogin"`
	UserDisplayName            string         `json:"userDisplayName"`
	UserPlan                   Plan           `json:"userPlan"`
	UserLevel                  float64        `json:"userLevel"`
	EnforceFunctionPermissions *bool          `json:"enforceFunctionPermissions,omitempty"`
	Authorization              *Authorization `json:"authorization,omitempty"`
	Argument                   *string        `json:"argument,omitempty"`
	Count                      float64        `json:"count"`
	EventData                  map[string]any `json:"eventData,omitempty"`
	EventsubData               map[string]any `json:"eventsubData,omitempty"`
	ExtraContext               map[string]any `json:"extraContext,omitempty"`
	Platform                   string         `json:"platform"`
	ScopeType                  string         `json:"scopeType"`
	ScopeName                  string         `json:"scopeName"`
	ScopeAliases               []string       `json:"scopeAliases"`
	CommandName                string         `json:"commandName"`
	CommandID                  string         `json:"commandId"`
	CommandRefBudget           RefBudgetJSON  `json:"commandRefBudget"`
	CommandRefDepth            *int           `json:"commandRefDepth,omitempty"`
	VisitedCommands            []string       `json:"visitedCommands"`
	CommandResponses           []string       `json:"commandResponses"`
	Variables                  []KeyValue     `json:"variables"`
	Arrays                     []KeyValue     `json:"arrays"`
	LoopVars                   []KeyValue     `json:"loopVars"`
	TimerDepth                 int            `json:"timerDepth"`
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return append([]string(nil), list...)
}

// SnapshotTimerContext copies the data of ec for a timer job.
func SnapshotTimerContext(ec *ExecutionContext) TimerContext {
	ec.ensure()
	enforce := !ec.SkipFunctionPermissions
	snap := TimerContext{
		BroadcasterID: ec.BroadcasterID, UserID: ec.UserID, UserLogin: ec.UserLogin,
		UserDisplayName: ec.UserDisplayName, UserPlan: ec.UserPlan, UserLevel: float64(ec.UserLevel),
		EnforceFunctionPermissions: &enforce, Count: ec.Count,
		EventData: ec.EventData, EventsubData: ec.EventsubData, ExtraContext: ec.ExtraContext,
		Platform: ec.Platform, ScopeType: ec.ScopeType, ScopeName: ec.ScopeName,
		ScopeAliases: nonNil(ec.ScopeAliases), CommandName: ec.CommandName, CommandID: ec.CommandID,
		CommandRefBudget: RefBudgetJSON{Remaining: ec.Budget.Remaining()},
		VisitedCommands:  sortedKeys(ec.VisitedCommands),
		CommandResponses: nonNil(ec.Run.Responses()),
		Variables:        []KeyValue{}, Arrays: []KeyValue{}, LoopVars: []KeyValue{},
		TimerDepth: ec.TimerDepth + 1,
	}
	if ec.Authorization != nil {
		a := *ec.Authorization
		if a.Identity != nil {
			id := *a.Identity
			id.Tags = append([]string{}, id.Tags...)
			a.Identity = &id
		}
		snap.Authorization = &a
	}
	if ec.Argument != "" {
		arg := ec.Argument
		snap.Argument = &arg
	}
	if ec.CommandRefDepth > 0 {
		depth := ec.CommandRefDepth
		snap.CommandRefDepth = &depth
	}
	for _, k := range sortedKeys(ec.Variables) {
		snap.Variables = append(snap.Variables, KeyValue{k, ec.Variables[k]})
	}
	for _, k := range sortedKeys(ec.Arrays) {
		snap.Arrays = append(snap.Arrays, KeyValue{k, nonNil(ec.Arrays[k])})
	}
	for _, k := range sortedKeys(ec.LoopVars) {
		snap.LoopVars = append(snap.LoopVars, KeyValue{k, ec.LoopVars[k]})
	}
	return snap
}

// RestoreTimerContext rebuilds the context of a due timer on top of a
// freshly built base (current plan, stores, callbacks), exactly like the
// bot: saved identity and data win, the plan is the channel's current one.
func RestoreTimerContext(base *ExecutionContext, saved TimerContext) *ExecutionContext {
	ec := base.Clone()
	ec.ensure()
	ec.BroadcasterID, ec.UserID, ec.UserLogin, ec.UserDisplayName = saved.BroadcasterID, saved.UserID, saved.UserLogin, saved.UserDisplayName
	ec.UserLevel = int(math.Trunc(saved.UserLevel))
	if saved.EnforceFunctionPermissions != nil {
		ec.SkipFunctionPermissions = !*saved.EnforceFunctionPermissions
	}
	// A timer enforcing caller permissions cannot borrow an identity from
	// the freshly built streamer context, even for an older snapshot.
	if saved.Authorization != nil || !ec.SkipFunctionPermissions {
		ec.Authorization = saved.Authorization
	}
	if saved.Argument != nil {
		ec.Argument = *saved.Argument
	}
	ec.Count = saved.Count
	if saved.EventData != nil {
		ec.EventData = saved.EventData
	}
	if saved.EventsubData != nil {
		ec.EventsubData = saved.EventsubData
	}
	if saved.ExtraContext != nil {
		ec.ExtraContext = saved.ExtraContext
	}
	if saved.Platform != "" {
		ec.Platform = saved.Platform
	}
	ec.ScopeType, ec.ScopeName, ec.ScopeAliases = saved.ScopeType, saved.ScopeName, nonNil(saved.ScopeAliases)
	ec.CommandName, ec.CommandID = saved.CommandName, saved.CommandID
	ec.Budget = NewRefBudget(saved.CommandRefBudget.Remaining)
	if saved.CommandRefDepth != nil {
		ec.CommandRefDepth = *saved.CommandRefDepth
	}
	ec.VisitedCommands = map[string]bool{}
	for _, k := range saved.VisitedCommands {
		ec.VisitedCommands[k] = true
	}
	ec.Run.SetResponses(saved.CommandResponses)
	ec.Variables = map[string]Value{}
	for _, kv := range saved.Variables {
		ec.Variables[kv.Key] = kv.Value
	}
	ec.Arrays = map[string][]string{}
	for _, kv := range saved.Arrays {
		list, _ := valuesToStrings(kv.Value)
		ec.Arrays[kv.Key] = nonNil(list)
	}
	ec.LoopVars = map[string]string{}
	for _, kv := range saved.LoopVars {
		ec.LoopVars[kv.Key] = Text(kv.Value)
	}
	ec.TimerDepth = saved.TimerDepth
	ec.Effect = nil
	return ec
}

func timerFail(message string) Value { return "timer: " + message }

// evalTimer validates a $(timer) call and schedules its unevaluated body.
func (e *Engine) evalTimer(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	if len(n.Args) < 2 {
		return timerFail("usage: $(timer seconds message_and_actions)"), ec, nil
	}
	if ec.TimerDepth >= MaxTimerDepth {
		return timerFail("maximum nested timer depth reached"), ec, nil
	}
	if ec.BroadcasterID == "" || ec.Platform != "twitch" {
		return timerFail("requires a Twitch channel"), ec, nil
	}
	// Timers never carry live effect authority, including the duration.
	noEffect := ec.Clone()
	noEffect.Effect = nil
	v, durationCtx, err := e.eval(ctx, n.Args[0], noEffect)
	if err != nil {
		return nil, durationCtx, err
	}
	resumed := durationCtx.Clone()
	resumed.Effect = ec.Effect
	seconds := ToNumber(v)
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 1 || seconds > MaxTimerSeconds {
		return timerFail(fmt.Sprintf("seconds must be between 1 and %d", MaxTimerSeconds)), resumed, nil
	}
	if e.timers == nil {
		e.logError("AST timer scheduling failed", map[string]any{"channelID": ec.BroadcasterID, "error": "no timer scheduler"})
		return timerFail("could not schedule timer"), resumed, nil
	}
	body := Root(append([]*Node(nil), n.Args[1:]...)...)
	if err := e.timers.ScheduleTimer(ctx, seconds, body, durationCtx); err != nil {
		e.logError("AST timer scheduling failed", map[string]any{"channelID": ec.BroadcasterID, "error": err.Error()})
		return timerFail("could not schedule timer"), resumed, nil
	}
	return "", resumed, nil
}
