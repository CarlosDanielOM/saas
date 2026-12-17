package functions

import (
	"context"
	"strconv"
	"strings"

	"dimacron/internal/ast"
)

func countHandler(_ context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	ctx := call.Context
	raw := FirstTruthy([]any{Arg(args, 0), ctx.Argument, "0"}, "0")
	incrementArg := ValueString(raw)
	if incrementArg != "0" {
		incrementArg = strings.ReplaceAll(incrementArg, "+", "")
	}
	increment := ParseIntOrZero(incrementArg)
	newCount := ctx.Count + int(increment)
	ctx.Count = newCount
	ctx.CountModified = true
	return strconv.Itoa(newCount), nil
}

func scountHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	ctx := call.Context
	ctx.Count++
	ctx.CountModified = true
	return strconv.Itoa(ctx.Count), nil
}

func bitsHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	ctx := call.Context
	if ctx.ExtraContext != nil {
		if bits, ok := ctx.ExtraContext["bits"]; ok && bits != nil {
			return ValueString(bits), nil
		}
	}
	return "0", nil
}

func registerCountFunctions(r *ast.Registry, _ Adapters) error {
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "count",
			handler: countHandler,
			meta: ast.FunctionMeta{
				Description: "Persistent per-command counter: adds the increment and returns the total. With no inline increment, a signed chat argument such as -3 is supported; inline signed numbers are not.",
				Syntax:      "count [increment]",
				Category:    "counters",
				Examples:    []string{"count", "count 5"},
				Keywords:    []string{"counter", "contador", "increment", "times used", "veces usado"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "scount",
			handler: scountHandler,
			meta: ast.FunctionMeta{
				Description: "Simple counter: increments the per-command count by 1 and returns the new value.",
				Syntax:      "scount",
				Category:    "counters",
				Examples:    []string{"scount"},
				Keywords:    []string{"counter", "contador", "increment by one"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "bits",
			handler: bitsHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the bits amount of the current cheer event context (0 outside cheer events).",
				Syntax:      "bits",
				Category:    "counters",
				Examples:    []string{"bits"},
				Keywords:    []string{"bits", "cheer", "cheer amount"},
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
