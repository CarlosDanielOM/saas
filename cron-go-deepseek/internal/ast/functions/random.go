package functions

import (
	"context"
	"math"
	"math/rand/v2"
	"strconv"

	"dimacron/internal/ast"
)

func randomHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	raw := ValueString(FirstTruthy([]any{Arg(args, 0), "100"}, "100"))
	maxNumber, ok := ParseIntPrefix(raw)
	if !ok || maxNumber == 0 {
		maxNumber = 100
	}
	value := int64(math.Floor(rand.Float64() * float64(maxNumber)))
	return strconv.FormatInt(value, 10), nil
}

func registerRandomFunctions(r *ast.Registry, _ Adapters) error {
	return r.Register("random", randomHandler, ast.FunctionMeta{
		Description: "Returns a random integer from 0 up to max-1. Max defaults to 100.",
		Syntax:      "random [max]",
		Category:    "random",
		Examples:    []string{"random", "random 50"},
		Keywords:    []string{"dice", "random number", "numero aleatorio", "dado", "azar"},
	})
}
