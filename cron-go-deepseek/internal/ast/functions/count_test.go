package functions

import (
	"context"
	"testing"

	"dimacron/internal/ast"
)

func TestCountFunctions(t *testing.T) {
	ctx := context.Background()
	c := ast.NewContext()

	call := &ast.Call{Context: c}
	value, err := countHandler(ctx, call, nil)
	if err != nil || value != "0" || c.Count != 0 || !c.CountModified {
		t.Fatalf("count empty = %#v, %v; count=%d modified=%v", value, err, c.Count, c.CountModified)
	}
	value, err = countHandler(ctx, call, []ast.Value{"5"})
	if err != nil || value != "5" || c.Count != 5 || !c.CountModified {
		t.Fatalf("count 5 = %#v, %v; count=%d", value, err, c.Count)
	}
	// Inline plus signs are stripped.
	value, err = countHandler(ctx, call, []ast.Value{"+7"})
	if err != nil || value != "12" {
		t.Fatalf("count +7 = %#v, %v", value, err)
	}
	// parseInt prefix behavior matches baseline.
	value, err = countHandler(ctx, call, []ast.Value{"3abc"})
	if err != nil || value != "15" {
		t.Fatalf("count 3abc = %#v, %v", value, err)
	}
	// Non-numeric increment is 0.
	value, err = countHandler(ctx, call, []ast.Value{"nope"})
	if err != nil || value != "15" {
		t.Fatalf("count nope = %#v, %v", value, err)
	}

	// With no inline arg, the chat argument wins and supports a signed value.
	c2 := ast.NewContext()
	c2.Count = 10
	c2.Argument = "-3"
	call2 := &ast.Call{Context: c2}
	value, err = countHandler(ctx, call2, nil)
	if err != nil || value != "7" || c2.Count != 7 {
		t.Fatalf("count argument -3 = %#v, %v; count=%d", value, err, c2.Count)
	}
	// An explicitly empty inline arg falls back to the chat argument.
	value, err = countHandler(ctx, call2, []ast.Value{""})
	if err != nil || value != "4" {
		t.Fatalf("count empty inline = %#v, %v; count=%d", value, err, c2.Count)
	}

	c3 := ast.NewContext()
	call3 := &ast.Call{Context: c3}
	value, err = scountHandler(ctx, call3, nil)
	if err != nil || value != "1" || c3.Count != 1 || !c3.CountModified {
		t.Fatalf("scount = %#v, %v; count=%d modified=%v", value, err, c3.Count, c3.CountModified)
	}
	value, err = scountHandler(ctx, call3, nil)
	if err != nil || value != "2" || c3.Count != 2 {
		t.Fatalf("scount 2 = %#v, %v; count=%d", value, err, c3.Count)
	}
}

func TestBitsFunction(t *testing.T) {
	ctx := context.Background()
	c := ast.NewContext()
	call := &ast.Call{Context: c}
	if value, err := bitsHandler(ctx, call, nil); err != nil || value != "0" {
		t.Fatalf("bits without extra = %#v, %v", value, err)
	}
	c.ExtraContext = map[string]any{"bits": float64(25)}
	if value, err := bitsHandler(ctx, call, nil); err != nil || value != "25" {
		t.Fatalf("bits 25 = %#v, %v", value, err)
	}
	c.ExtraContext = map[string]any{"bits": nil}
	if value, err := bitsHandler(ctx, call, nil); err != nil || value != "0" {
		t.Fatalf("bits nil = %#v, %v", value, err)
	}
	c.ExtraContext = map[string]any{"bits": "100"}
	if value, err := bitsHandler(ctx, call, nil); err != nil || value != "100" {
		t.Fatalf("bits string = %#v, %v", value, err)
	}
}

func TestCountRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerCountFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerCountFunctions: %v", err)
	}
	for _, name := range []string{"count", "scount", "bits"} {
		meta, ok := registry.GetMetadata(name)
		if !ok {
			t.Fatalf("missing metadata for %s", name)
		}
		if meta.Category != "counters" {
			t.Fatalf("%s category = %q", name, meta.Category)
		}
	}
}
