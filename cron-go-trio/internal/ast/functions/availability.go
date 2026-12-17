package functions

import (
	"fmt"

	"dimacron/internal/ast"
	"dimacron/internal/timers"
)

func registerAvailability(r *ast.Registry, d Deps) error {
	service := timers.NewAvailability(d.Env, d.Twitch)
	for _, kind := range timers.AvailabilityKinds() {
		for _, enabled := range []bool{true, false} {
			verb, translation, description := "enable", "activar", "Enables"
			if !enabled {
				verb, translation, description = "disable", "desactivar", "Disables"
			}
			name := verb + "." + kind
			example := name + ` "Hydrate"`
			if kind == "command" {
				example = name + " discord"
			}
			handler := func(c *ast.Call) (ast.Value, error) {
				target := ast.Trim(textArg(c, 0))
				if len(c.Args) > 2 || target == "" {
					return `Usage: $(` + name + ` "name" [seconds]) — quote names containing spaces`, nil
				}
				var seconds *float64
				if len(c.Args) == 2 {
					duration := ast.ToNumber(c.Args[1])
					seconds = &duration
				}
				if _, err := service.Set(c.Ctx, kind, c.Exec.BroadcasterID, target, enabled, seconds); err != nil {
					return name + ": " + err.Error(), nil
				}
				return "", nil
			}
			err := r.Register(name, handler, &ast.Metadata{
				Description: fmt.Sprintf("%s a %s in this channel. Quote names containing spaces. Optional 1-%d seconds restores the previous state after the duration, including after restarts. Repeating the same timed change extends it; omitting duration cancels any pending restoration.", description, kind, timers.MaxAvailabilitySeconds),
				Syntax:      name + ` "name" [seconds]`, Category: "availability", Examples: []string{example, example + " 300"},
				MinUserLevel: 7, Destructive: !enabled, Keywords: []string{verb, kind, "temporary", "availability", translation},
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}
