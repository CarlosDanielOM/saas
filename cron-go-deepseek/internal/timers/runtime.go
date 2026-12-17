package timers

import (
	"context"
	"errors"
	"strings"

	"dimacron/internal/ast"
)

// TimerUserLevel is the authored permission level used by timer messages.
const TimerUserLevel = 10

// TimerMessageOptions are the inputs to renderTimerMessage.
type TimerMessageOptions struct {
	ChannelID    string
	StreamerName string
	TimerName    string
	Message      string
	PlanTier     ast.Plan
}

// TimerExecutor is the shared ast.Engine Execute boundary.
type TimerExecutor interface {
	Execute(ctx context.Context, req ast.Request) (ast.Result, error)
}

// BuildTimerRequest mirrors timer_runtime.ts plus deliverAstMessage: the
// synthetic broadcaster chatter context renders and delivers in ModeExecute
// with origin "timer".
func BuildTimerRequest(options TimerMessageOptions) ast.Request {
	streamerLogin := strings.ToLower(options.StreamerName)
	eventData := map[string]any{
		"chatter_user_id":        options.ChannelID,
		"chatter_user_login":     streamerLogin,
		"chatter_user_name":      options.StreamerName,
		"broadcaster_user_id":    options.ChannelID,
		"broadcaster_user_login": streamerLogin,
		"broadcaster_user_name":  options.StreamerName,
		"badges":                 []any{},
	}
	level := TimerUserLevel
	return ast.Request{
		Mode:   ast.ModeExecute,
		Source: options.Message,
		Context: ast.ContextSpec{
			Platform:  "twitch",
			ChannelID: options.ChannelID,
			ScopeType: "timer",
			ScopeName: options.TimerName,
			Argument:  "",
			UserPlan:  options.PlanTier,
			UserLevel: &level,
			EventData: eventData,
		},
		Delivery: ast.DeliveryOptions{
			ChatEnabled: true,
			Origin:      "timer",
		},
	}
}

// RenderTimerMessage executes a timer template through the shared engine and
// trims the rendered outer text like renderTimerMessage.
func RenderTimerMessage(ctx context.Context, executor TimerExecutor, options TimerMessageOptions) (ast.Result, error) {
	if executor == nil {
		return ast.Result{}, errors.New("timer: nil executor")
	}
	result, err := executor.Execute(ctx, BuildTimerRequest(options))
	if err != nil {
		return ast.Result{}, err
	}
	result.ParsedText = TrimJSWhitespace(result.ParsedText)
	return result, nil
}
