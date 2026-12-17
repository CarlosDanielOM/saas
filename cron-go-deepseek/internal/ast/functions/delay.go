package functions

import (
	"context"
	"fmt"
	"math"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

const maxDelaySeconds = 60

func delayHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if len(args) == 0 {
		return "delay: missing argument (seconds)", nil
	}
	raw := args[0]
	seconds, okNumber := ParseJavascriptNumber(raw)
	if !okNumber || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return fmt.Sprintf("delay: \"%s\" is not a valid number", ValueString(raw)), nil
	}
	if seconds < 0 || seconds > maxDelaySeconds {
		return fmt.Sprintf("delay: must be between 0 and %d seconds", maxDelaySeconds), nil
	}
	duration := time.Duration(RoundMilliseconds(seconds)) * time.Millisecond
	var clock platform.Clock = platform.RealClock{}
	if call != nil && call.Env != nil && call.Env.Clock != nil {
		clock = call.Env.Clock
	}
	if err := clock.Sleep(ctx, duration); err != nil {
		return "", err
	}
	return "", nil
}

func breakHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	call.Context.LoopExit = ast.LoopExitBreak
	return "", nil
}

func continueHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	call.Context.LoopExit = ast.LoopExitContinue
	return "", nil
}

func registerDelayFunctions(r *ast.Registry, _ Adapters) error {
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "timer",
			handler: timerHandler,
			meta: ast.FunctionMeta{
				Description: "Schedules an unevaluated message and its nested actions after 1-604800 seconds. Returns immediately. Survives bot restarts in cache; overdue jobs run within a 10-minute grace period, then expire. Each invocation creates a separate timer; execution is at most once.",
				Syntax:      "timer seconds message_and_actions",
				Category:    "flow",
				Examples:    []string{"timer 300 5 minutes over! $(trigger.send hurray)"},
				Keywords:    []string{"timer", "schedule", "countdown", "temporizador", "deferred"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "delay",
			handler: delayHandler,
			meta: ast.FunctionMeta{
				Description: "Pauses execution for the given number of seconds (0-60). Used to sequence multi-step command flows.",
				Syntax:      "delay seconds",
				Category:    "flow",
				Examples:    []string{"delay 3"},
				Keywords:    []string{"delay", "wait", "pause", "esperar", "pausa", "segundos"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "break",
			handler: breakHandler,
			meta: ast.FunctionMeta{
				Description: "Exits the current loop immediately.",
				Syntax:      "break",
				Category:    "flow",
				Examples:    []string{"break"},
				Keywords:    []string{"break", "exit loop", "salir del bucle"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "continue",
			handler: continueHandler,
			meta: ast.FunctionMeta{
				Description: "Skips the rest of the current loop iteration and continues with the next one.",
				Syntax:      "continue",
				Category:    "flow",
				Examples:    []string{"continue"},
				Keywords:    []string{"continue", "skip iteration", "continuar bucle"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
	}
	for _, fn := range functions {
		if err := r.Register(fn.name, fn.handler, fn.meta); err != nil {
			return err
		}
	}
	return nil
}
