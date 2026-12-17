package ast

import (
	"context"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"dimacron/internal/platform"
)

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	registry := NewRegistry()
	must := func(name string, handler Handler, meta FunctionMeta) {
		t.Helper()
		if err := registry.Register(name, handler, meta); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	must("say", func(_ context.Context, _ *Call, args []Value) (Value, error) {
		parts := make([]string, 0, len(args))
		for _, arg := range args {
			parts = append(parts, jsStringNullish(arg))
		}
		return strings.Join(parts, " "), nil
	}, FunctionMeta{Description: "say", Syntax: "say text", Category: "test"})
	must("noop", func(_ context.Context, _ *Call, _ []Value) (Value, error) {
		return "", nil
	}, FunctionMeta{Description: "noop", Syntax: "noop", Category: "test"})
	must("upper", func(_ context.Context, _ *Call, args []Value) (Value, error) {
		parts := make([]string, 0, len(args))
		for _, arg := range args {
			parts = append(parts, strings.ToUpper(jsStringNullish(arg)))
		}
		return strings.Join(parts, " "), nil
	}, FunctionMeta{Description: "upper", Syntax: "upper text", Category: "string"})
	must("length", func(_ context.Context, _ *Call, args []Value) (Value, error) {
		parts := make([]string, 0, len(args))
		for _, arg := range args {
			parts = append(parts, jsStringNullish(arg))
		}
		return jsString(utf8.RuneCountInString(strings.Join(parts, " "))), nil
	}, FunctionMeta{Description: "length", Syntax: "length text", Category: "string"})
	must("slice", func(_ context.Context, _ *Call, args []Value) (Value, error) {
		if len(args) < 2 {
			return "", nil
		}
		start := int(toNumberSafe(args[0]))
		text := make([]string, 0, len(args)-1)
		for _, arg := range args[1:] {
			text = append(text, jsStringNullish(arg))
		}
		runes := []rune(strings.Join(text, " "))
		if start < 0 {
			start = len(runes) + start
		}
		if start < 0 || start > len(runes) {
			return "", nil
		}
		return string(runes[start:]), nil
	}, FunctionMeta{Description: "slice", Syntax: "slice start text", Category: "string"})
	must("break", func(_ context.Context, call *Call, _ []Value) (Value, error) {
		call.Context.LoopExit = LoopExitBreak
		return "", nil
	}, FunctionMeta{Description: "break", Syntax: "break", Category: "flow"})
	must("continue", func(_ context.Context, call *Call, _ []Value) (Value, error) {
		call.Context.LoopExit = LoopExitContinue
		return "", nil
	}, FunctionMeta{Description: "continue", Syntax: "continue", Category: "flow"})
	must("probe", func(_ context.Context, _ *Call, _ []Value) (Value, error) {
		return "PROBE", nil
	}, FunctionMeta{Description: "probe", Syntax: "probe", Category: "test"})
	return registry
}

func evalSource(t *testing.T, source string, ctx *Context, registry *Registry) Value {
	t.Helper()
	parsed := Parse(source)
	if parsed.Error != "" {
		t.Fatalf("Parse(%q) error = %q", source, parsed.Error)
	}
	value, err := EvaluateNode(context.Background(), parsed.Ast, &Call{Context: ctx}, registry)
	if err != nil {
		t.Fatalf("EvaluateNode(%q) error = %v", source, err)
	}
	return value
}

func TestParserTokenizerBaseline(t *testing.T) {
	registry := testRegistry(t)
	context := NewContext()
	if got := evalSource(t, "$(say score (5-3))", context, registry); got != "score ( 5 - 3 )" {
		t.Fatalf("parens = %#v", got)
	}
	if got := evalSource(t, "$(say nested ((deep)) end)", context, registry); got != "nested ( ( deep ) ) end" {
		t.Fatalf("nested parens = %#v", got)
	}
	if got := evalSource(t, `$(say hello \:\))`, context, registry); got != "hello :)" {
		t.Fatalf("escaped paren = %#v", got)
	}
	if got := evalSource(t, `$(say what\?)`, context, registry); got != "what?" {
		t.Fatalf("escaped ? = %#v", got)
	}
	if got := evalSource(t, `$(say escaped \( and \) here)`, context, registry); got != "escaped ( and ) here" {
		t.Fatalf("escaped parens = %#v", got)
	}
	if got := evalSource(t, `$(say backslash \\)`, context, registry); got != `backslash \` {
		t.Fatalf("escaped backslash = %#v", got)
	}
	if got := evalSource(t, `%(mood \:\)) %(mood)`, context, registry); got != ":)" {
		t.Fatalf("escaped variable = %#v", got)
	}
	if got := evalSource(t, `$(say "quoted :) here")`, context, registry); got != "quoted :) here" {
		t.Fatalf("quoted = %#v", got)
	}
	if got := evalSource(t, "$(say https://example.com/path)", context, registry); got != "https://example.com/path" {
		t.Fatalf("url = %#v", got)
	}
	if got := evalSource(t, "$(noop %(a 1) %(a 2)) %(a)", context, registry); got != "2" {
		t.Fatalf("sequential args = %#v", got)
	}
	if got := evalSource(t, "$(say hello world) tail", context, registry); got != "hello world tail" {
		t.Fatalf("root join = %#v", got)
	}
	if got := evalSource(t, "$(say héllo)", context, registry); got != "héllo" {
		t.Fatalf("unicode literal = %#v", got)
	}

	for _, source := range []string{"$(user", "%(x", `"unterminated`, "%[one,two"} {
		parsed := Parse(source)
		if parsed.Error == "" || !strings.Contains(strings.ToLower(parsed.Error), "unclosed") {
			t.Fatalf("Parse(%q) error = %q, want unclosed", source, parsed.Error)
		}
	}
	for _, source := range []string{"$(user))", "%(x])", "*(1 + 2))"} {
		parsed := Parse(source)
		if parsed.Error == "" || !strings.Contains(strings.ToLower(parsed.Error), "unexpected closing") {
			t.Fatalf("Parse(%q) error = %q, want unexpected closing", source, parsed.Error)
		}
	}
}

func TestTemplateInterpolationAndErrors(t *testing.T) {
	registry := testRegistry(t)
	ctx := NewContext()
	ctx.Variables["x"] = "world"
	if got := evalSource(t, `"Hello ${%(x)}"`, ctx, registry); got != "Hello world" {
		t.Fatalf("template = %#v", got)
	}
	parsed := Parse(`"Hello ${%(x}"`)
	if parsed.Error != "" {
		t.Fatalf("template parse error = %q", parsed.Error)
	}
	value, err := EvaluateNode(context.Background(), parsed.Ast, &Call{Context: NewContext()}, registry)
	if err != nil {
		t.Fatalf("template eval error = %v", err)
	}
	if !strings.Contains(jsString(value), "[Parse error:") {
		t.Fatalf("malformed interpolation = %#v", value)
	}
}

func TestArraysAndVariablesBaseline(t *testing.T) {
	registry := testRegistry(t)
	context := NewContext()
	context.Variables["items"] = `["a","b","c"]`
	cases := []struct {
		source string
		want   string
	}{
		{"%[apple, banana, cherry][1]", "banana"},
		{"%[a, b][].length", "2"},
		{"%[x, y, z][-1]", "z"},
		{"%[1,2,3]", "1,2,3"},
		{"*(%[1,2,3][].length * 1.5)", "4.5"},
		{"%(items[-1])", "c"},
		{"%(items[-3])", "a"},
		{"%(items[-4])", ""},
		{"%(items[*(1+1)])", "c"},
		{"^(items[-1])", "true"},
		{"^(items[-9])", "false"},
		{"*(5.5 > 5 ? \"yes\" : \"no\")", "yes"},
		{"*(1.5 + 2.25)", "3.75"},
		{"%(items[].length)", "3"},
		{"*(5abc == 5 ? \"yes\" : \"no\")", "no"},
		{"*(5 == 5 ? \"yes\" : \"no\")", "yes"},
		{"*(^(items) ? \"yes\" : \"no\")", "yes"},
	}
	for _, tc := range cases {
		if got := evalSource(t, tc.source, context, registry); got != tc.want {
			t.Fatalf("%s = %#v, want %q", tc.source, got, tc.want)
		}
	}

	context2 := NewContext()
	context2.Variables["items"] = `["a","b","c"]`
	if got := evalSource(t, "%del(items[1]) %(items[])", context2, registry); got != `["a","c"]` {
		t.Fatalf("delete index = %#v", got)
	}
	context3 := NewContext()
	context3.Variables["items"] = `["a","b","c"]`
	if got := evalSource(t, "%del(items[]) %(items[])", context3, registry); got != "[]" {
		t.Fatalf("clear array = %#v", got)
	}
	context4 := NewContext()
	context4.Variables["items"] = `["a","b","c"]`
	if got := evalSource(t, "%(items[-1] ZZZ) %(items[])", context4, registry); got != `["a","b","ZZZ"]` {
		t.Fatalf("set index = %#v", got)
	}
	if got := evalSource(t, `%(out[] one) %(out[] two) %(out[].length)`, NewContext(), registry); got != "2" {
		t.Fatalf("append array = %#v", got)
	}
}

func TestTernaryEmptyConsequent(t *testing.T) {
	registry := testRegistry(t)
	context := NewContext()
	context.Variables["sumiso"] = "17"
	if got := evalSource(t, "*(^(sumiso) ? : %(sumiso 42))", context, registry); got != "" {
		t.Fatalf("ternary = %#v", got)
	}
	if got := context.Variables["sumiso"]; got != "17" {
		t.Fatalf("sumiso = %#v", got)
	}
}

func TestLoopsBaseline(t *testing.T) {
	registry := testRegistry(t)
	context := NewContext()
	context.Variables["items"] = `["a","b","c"]`
	if got := evalSource(t, "*(for #item in %(items[]) { %(out[] #item) }) %(out[])", context, registry); got != `["a","b","c"]` {
		t.Fatalf("foreach = %#v", got)
	}
	if got := evalSource(t, "*(for #i = 0; #i < 3; #i++ { %(out2[] #i) }) %(out2[])", NewContext(), registry); got != `["0","1","2"]` {
		t.Fatalf("range = %#v", got)
	}
	continueCtx := NewContext()
	if got := evalSource(t, `*(for #i = 0; #i < 5; #i++ { *(#i == 2 ? $(continue) : "") %(out[] #i) }) %(out[])`, continueCtx, registry); got != `["0","1","3","4"]` {
		t.Fatalf("continue = %#v", got)
	}
	breakCtx := NewContext()
	if got := evalSource(t, `*(for #i = 0; #i < 6; #i++ { *(#i == 3 ? $(break) : "") %(out[] #i) }) %(out[])`, breakCtx, registry); got != `["0","1","2"]` {
		t.Fatalf("break = %#v", got)
	}
	freeCtx := NewContext()
	freeCtx.UserPlan = PlanFree
	if got := evalSource(t, "*(for #i = 0; #i < 40; #i++ { %(out[] #i) }) %(out[].length)", freeCtx, registry); got != "25" {
		t.Fatalf("free loop limit = %#v", got)
	}
	if got := evalSource(t, "#count", NewContext(), registry); got != "#count" {
		t.Fatalf("bare loop var = %#v", got)
	}
}

func TestFunctionLoopExitAndHydration(t *testing.T) {
	registry := testRegistry(t)
	context := NewContext()
	if got := evalSource(t, `*(for #i = 0; #i < 3; #i++ { %(x[] #i) }) %(x[])`, context, registry); got != `["0","1","2"]` {
		t.Fatalf("loop array = %#v", got)
	}
	if got := evalSource(t, `$(test.gated7)`, context, registry); got != "[Unknown function: test.gated7]" {
		t.Fatalf("unknown = %#v", got)
	}
}

func TestPermissionGateAndAuthoredBypass(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register("gated7", func(_ context.Context, _ *Call, _ []Value) (Value, error) {
		return "ran-ok", nil
	}, FunctionMeta{Description: "gated", Syntax: "gated7", Category: "test", MinUserLevel: 7}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("gated8", func(_ context.Context, _ *Call, _ []Value) (Value, error) {
		return "ran8", nil
	}, FunctionMeta{Description: "gated", Syntax: "gated8", Category: "test", MinUserLevel: 8}); err != nil {
		t.Fatal(err)
	}
	ctx := NewContext()
	ctx.EnforceFunctionPermissions = true
	ctx.UserLevel = 1
	if got := evalSource(t, "$(gated7)", ctx, registry); got != BuildPermissionDeniedMessage("gated7", 7, 1) {
		t.Fatalf("denied = %#v", got)
	}
	ctx.UserLevel = 7
	if got := evalSource(t, "$(gated8)", ctx, registry); got != BuildPermissionDeniedMessage("gated8", 8, 7) {
		t.Fatalf("denied 7<8 = %#v", got)
	}
	ctx.UserLevel = 1
	ctx.EnforceFunctionPermissions = false
	if got := evalSource(t, "$(gated7)", ctx, registry); got != "ran-ok" {
		t.Fatalf("authored bypass = %#v", got)
	}
}

func TestUTF8RuneSemantics(t *testing.T) {
	registry := testRegistry(t)
	context := NewContext()
	if got := evalSource(t, `$(length "ñ😀")`, context, registry); got != "2" {
		t.Fatalf("length = %#v", got)
	}
	if got := evalSource(t, `$(slice 1 "ñ😀")`, context, registry); got != "😀" {
		t.Fatalf("slice = %#v", got)
	}
	upper := evalSource(t, `$(upper "ñandú")`, context, registry)
	if !utf8.ValidString(upper.(string)) || upper != "ÑANDÚ" {
		t.Fatalf("upper = %#v", upper)
	}
	inputs := []string{`ñandú 😀`, `"ñ😀"`, `%(v ñ😀)`}
	for _, source := range inputs {
		parsed := Parse(source)
		if parsed.Error != "" {
			t.Fatalf("Parse(%q) error = %q", source, parsed.Error)
		}
	}
}

func TestRenderScanningAndUnescape(t *testing.T) {
	if got := UnescapeRenderedText(`\$ \% \* \# \^`); got != "$ % * # ^" {
		t.Fatalf("UnescapeRenderedText = %q", got)
	}
	segments := ScanSourceSegments(`before \$(user) after %(x) tail`)
	if len(segments) != 3 {
		t.Fatalf("segments = %#v", segments)
	}
	if segments[0].Kind != "text" || segments[0].Text != `before \$(user) after ` {
		t.Fatalf("segment0 = %#v", segments[0])
	}
	if segments[1].Kind != "expr" || segments[1].Source != "%(x)" {
		t.Fatalf("segment1 = %#v", segments[1])
	}
	if segments[2].Kind != "text" || segments[2].Text != " tail" {
		t.Fatalf("segment2 = %#v", segments[2])
	}
	segments = ScanSourceSegments("before $(user")
	if len(segments) != 2 || segments[1].Kind != "unclosed" || segments[1].Source != "$(user" {
		t.Fatalf("unclosed segments = %#v", segments)
	}
	registry := testRegistry(t)
	delivery := &recordingDelivery{}
	engine, err := NewEngine(&platform.Env{}, Deps{Store: newMemStore(), Registry: registry, Delivery: delivery})
	if err != nil {
		t.Fatal(err)
	}
	result, err := engine.Execute(context.Background(), Request{Mode: ModeRender, Source: "before $(user"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(result.ParsedText), "[parse error: unclosed expression]") {
		t.Fatalf("unclosed rendered = %q", result.ParsedText)
	}
}

func TestPermissionExpressionSemantics(t *testing.T) {
	everyoneExceptVip := map[string]any{
		"and": []any{
			map[string]any{"or": []any{map[string]any{"role": "everyone"}}},
			map[string]any{"not": map[string]any{"or": []any{map[string]any{"role": "vip"}}}},
		},
	}
	viewer := CreateUserIdentity(1, nil, "42", "viewer")
	vip := CreateUserIdentity(5, []string{"vip"}, "43", "vip")
	broadcaster := CreateBroadcasterIdentity()
	if !CommandAllowed(everyoneExceptVip, nil, viewer) {
		t.Fatal("viewer should be allowed")
	}
	if CommandAllowed(everyoneExceptVip, nil, vip) {
		t.Fatal("vip should be excluded")
	}
	if !CommandAllowed(everyoneExceptVip, nil, broadcaster) {
		t.Fatal("broadcaster override")
	}
	if CommandAllowed(map[string]any{"bogus": true}, nil, broadcaster) {
		t.Fatal("invalid expression must fail closed even for broadcaster")
	}
	if CommandAllowed(nil, "7", CreateUserIdentity(6, nil, "", "")) {
		t.Fatal("legacy level 6 < 7")
	}
	if !CommandAllowed(nil, "7", CreateUserIdentity(7, nil, "", "")) {
		t.Fatal("legacy level 7 >= 7")
	}
	parsed := ParseUserIdentity(map[string]any{"level": float64(99), "tags": []any{"vip", "nope"}, "userId": "42", "login": "Viewer"}, 1)
	if parsed.Level != 10 || !parsed.HasTag("vip") || !parsed.HasTag("everyone") || parsed.HasTag("nope") ||
		parsed.UserID != "42" || parsed.Login != "viewer" {
		t.Fatalf("parsed identity = %#v", parsed)
	}
}

func TestBinaryNumericHelpers(t *testing.T) {
	if safeCompare("5", "==", "5") != true || safeCompare("5abc", "==", "5") != false {
		t.Fatalf("safeCompare numeric mismatch")
	}
	f := math.Copysign(0, -1)
	if formatJSNumber(f) != "0" {
		t.Fatalf("-0 format = %q", formatJSNumber(f))
	}
	if formatJSNumber(1e-7) != "1e-7" || formatJSNumber(1e21) != "1e+21" {
		t.Fatalf("scientific format = %q %q", formatJSNumber(1e-7), formatJSNumber(1e21))
	}
}
