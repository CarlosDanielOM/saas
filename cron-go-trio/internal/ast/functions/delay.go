package functions

import (
	"math"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

func registerDelay(r *ast.Registry, d Deps) error {
	// The engine owns timer and evaluates its body lazily.
	if err := registerBuiltin(r, "delay", func(c *ast.Call) (ast.Value, error) {
		if len(c.Args) == 0 {
			return "delay: missing argument (seconds)", nil
		}
		raw := c.Args[0]
		seconds := ast.ToNumber(raw)
		if !doc.IsFinite(seconds) {
			return "delay: \"" + ast.JSString(raw) + "\" is not a valid number", nil
		}
		if seconds < 0 || seconds > 60 {
			return "delay: must be between 0 and 60 seconds", nil
		}
		return "", d.Env.Clock.Sleep(c.Ctx, time.Duration(math.Round(seconds*1000))*time.Millisecond)
	}); err != nil {
		return err
	}
	for _, name := range []string{"break", "continue"} {
		if err := registerBuiltin(r, name, func(c *ast.Call) (ast.Value, error) { c.Exec.LoopExit = ast.LoopExit(name); return "", nil }); err != nil {
			return err
		}
	}
	return nil
}
