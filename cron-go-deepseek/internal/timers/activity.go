package timers

import (
	"context"

	"dimacron/internal/ast"
)

// TimerActivity is the firing data passed to recordCommandActivity by the
// timer worker.
type TimerActivity struct {
	ChannelID  string
	Name       string
	Trigger    string
	Func       string
	Key        string
	Outcome    string
	Reason     string
	Error      string
	DurationMs int64
}

// ActivityRecorder writes owner debug activity rows.
type ActivityRecorder interface {
	Record(ctx context.Context, input ast.ActivityInput) error
}

// TimerCommandActivity mirrors commandActivity for a timer firing: kind
// command, trigger/func facts, no actor/text/ref/dedupe key and an optional
// error fact.
func TimerCommandActivity(input TimerActivity) ast.ActivityInput {
	data := map[string]any{}
	if input.Func != "" {
		data["func"] = input.Func
	}
	if input.Trigger != "" {
		data["trigger"] = input.Trigger
	}
	if input.Error != "" {
		data["error"] = input.Error
	}
	return ast.ActivityInput{
		Kind:       "command",
		Name:       input.Name,
		ChannelID:  input.ChannelID,
		Outcome:    input.Outcome,
		Reason:     input.Reason,
		DurationMs: input.DurationMs,
		Data:       data,
		Service:    "cron",
	}
}

// RecordTimerCommandActivity records one timer activity row and never lets a
// debug-row failure change timer delivery.
func RecordTimerCommandActivity(ctx context.Context, recorder ActivityRecorder, input TimerActivity) {
	if recorder == nil {
		return
	}
	defer func() {
		_ = recover()
	}()
	_ = recorder.Record(ctx, TimerCommandActivity(input))
}
