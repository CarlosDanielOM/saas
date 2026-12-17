package functions

import (
	"context"

	"dimacron/internal/ast"
)

// timerHandler mirrors the baseline lazy registration in delay.functions.ts:
// the evaluator intercepts `timer` before evaluating its arguments and runs
// evaluateTimer, which schedules the unevaluated root body. Direct registry
// invocation through the baseline FunctionHandler also returned the empty
// string; registration supplies the catalog metadata.
func timerHandler(_ context.Context, _ *ast.Call, _ []ast.Value) (ast.Value, error) {
	return "", nil
}
