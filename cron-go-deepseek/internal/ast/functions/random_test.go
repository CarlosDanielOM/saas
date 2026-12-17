package functions

import (
	"context"
	"strconv"
	"testing"

	"dimacron/internal/ast"
)

func TestRandomHandler(t *testing.T) {
	ctx := context.Background()
	call := &ast.Call{Context: ast.NewContext()}
	for i := 0; i < 300; i++ {
		value, err := randomHandler(ctx, call, nil)
		if err != nil {
			t.Fatalf("random error: %v", err)
		}
		n, err := strconv.Atoi(ValueString(value))
		if err != nil || n < 0 || n >= 100 {
			t.Fatalf("random default = %q, want [0,100)", ValueString(value))
		}
	}
	seen := make(map[int]bool)
	for i := 0; i < 300; i++ {
		value, _ := randomHandler(ctx, call, []ast.Value{"50"})
		n, err := strconv.Atoi(ValueString(value))
		if err != nil || n < 0 || n >= 50 {
			t.Fatalf("random 50 = %q, want [0,50)", ValueString(value))
		}
		seen[n] = true
	}
	if len(seen) < 2 {
		t.Fatalf("random 50 only produced %#v; RNG appears stuck", seen)
	}
	// Invalid and zero max fall back to 100.
	for _, arg := range []string{"abc", "0", "-0"} {
		value, _ := randomHandler(ctx, call, []ast.Value{arg})
		n, err := strconv.Atoi(ValueString(value))
		if err != nil || n < 0 || n >= 100 {
			t.Fatalf("random %q = %q, want [0,100)", arg, ValueString(value))
		}
	}
	// Negative max follows Math.floor(Math.random() * max) (baseline behavior).
	value, _ := randomHandler(ctx, call, []ast.Value{"-5"})
	n, err := strconv.Atoi(ValueString(value))
	if err != nil || n > 0 || n < -5 {
		t.Fatalf("random -5 = %q, want [-5,0]", ValueString(value))
	}
}
