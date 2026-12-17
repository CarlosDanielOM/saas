package functions

import (
	"context"
	"testing"
	"unicode/utf8"

	"dimacron/internal/ast"
)

func stringEval(t *testing.T, source string) string {
	t.Helper()
	registry := ast.NewRegistry()
	if err := registerStringFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerStringFunctions: %v", err)
	}
	parsed := ast.Parse(source)
	if parsed.Error != "" {
		t.Fatalf("Parse(%q) error = %q", source, parsed.Error)
	}
	call := &ast.Call{Context: ast.NewContext()}
	value, err := ast.EvaluateNode(context.Background(), parsed.Ast, call, registry)
	if err != nil {
		t.Fatalf("EvaluateNode(%q) error = %v", source, err)
	}
	return ValueString(value)
}

func TestStringHandlersBaseline(t *testing.T) {
	cases := []struct {
		source string
		want   string
	}{
		{"$(upper hello world)", "HELLO WORLD"},
		{"$(upper hola)", "HOLA"},
		{"$(lower HeLLo WoRLD)", "hello world"},
		{"$(title hello world)", "Hello World"},
		{"$(title \"hello   world\")", "Hello   World"},
		// Unquoted `-` before a non-ASCII letter is a separate tokenizer token,
		// so title sees three args and only capitalizes after whitespace.
		{"$(title héllo-ñandú)", "Héllo - Ñandú"},
		{"$(title \"héllo-ñandú\")", "Héllo-ñandú"},
		{"$(capitalize hELLO)", "HELLO"},
		{"$(capitalize \"ñandú\")", "Ñandú"},
		{"$(capitalize \"😀hola\")", "😀hola"},
		{"$(trim \"  padded  \")", "padded"},
		{"$(trim \"\\tñandú\\n\")", "ñandú"},
		{"$(length hello world)", "11"},
		{"$(length \"ñ😀\")", "2"},
		{"$(slice 0 5 hello world)", "hello"},
		{"$(slice 6 hello world)", "world"},
		{"$(slice 0 -6 hello world)", "hello"},
		{"$(slice -5 hello world)", "world"},
		{"$(slice hello world)", ""},
		{"$(slice -99 99 hello)", "hello"},
		{"$(slice 2 1 hello)", ""},
		{"$(slice 1 \"ñ😀z\")", "😀z"},
		{"$(slice 0 2 \"ñ😀z\")", "ñ😀"},
		{"$(replace o 0 foo boo)", "f00 b00"},
		{"$(replace \"old text\" \"new text\" the old text here)", "the new text here"},
		{"$(replace \"\" x hello)", "hello"},
		{"$(replace x y \"\")", ""},
		{"$(upper \"ñandú 😀\")", "ÑANDÚ 😀"},
	}
	for _, tc := range cases {
		if got := stringEval(t, tc.source); got != tc.want {
			t.Fatalf("%s = %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestStringUTF8DeliberateRuneSemantics(t *testing.T) {
	upper := stringEval(t, `$(upper "ñandú")`)
	if !utf8.ValidString(upper) || upper != "ÑANDÚ" {
		t.Fatalf("upper UTF-8 = %q (valid=%v)", upper, utf8.ValidString(upper))
	}
	if got := stringEval(t, "$(length \"e\u0301\")"); got != "2" {
		t.Fatalf("length combining rune = %q, want 2", got)
	}
	if got := stringEval(t, "$(length \"😀\")"); got != "1" {
		t.Fatalf("length emoji = %q, want 1 rune (not 2 UTF-16 units)", got)
	}
	if got := stringEval(t, "$(slice 1 \"ñ😀\")"); got != "😀" {
		t.Fatalf("slice unicode = %q, want 😀", got)
	}
}

func TestStringRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerStringFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerStringFunctions: %v", err)
	}
	names := []string{"upper", "lower", "title", "capitalize", "trim", "length", "slice", "replace"}
	for _, name := range names {
		meta, ok := registry.GetMetadata(name)
		if !ok {
			t.Fatalf("missing metadata for %s", name)
		}
		if meta.Category != "string" {
			t.Fatalf("%s category = %q, want string", name, meta.Category)
		}
		if len(meta.Examples) == 0 || meta.Description == "" || meta.Syntax == "" {
			t.Fatalf("%s incomplete metadata: %+v", name, meta)
		}
		if len(meta.Surfaces) != 1 || meta.Surfaces[0] != "authoring" {
			t.Fatalf("%s surfaces = %#v", name, meta.Surfaces)
		}
	}
}
