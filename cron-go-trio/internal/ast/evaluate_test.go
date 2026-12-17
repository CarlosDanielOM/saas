package ast

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCustomNodeReturnsSourceDiagnostic(t *testing.T) {
	te := newTestEngine(t, Options{})
	node := &Node{Type: NodeCustom, CustomType: "外部", Data: []byte(`{"type":"commandRef","commandName":"secret","args":[]}`)}
	ec := NewExecutionContext()
	got, err := te.Evaluate(t.Context(), node, ec)
	if err != nil || got.Value != "[Custom node not implemented: 外部]" || got.Context != ec || len(ec.Run.TakeReferences()) != 0 {
		t.Fatal(got, err)
	}
}

func TestParensEscapesAndArgs(t *testing.T) {
	te := newTestEngine(t, Options{})
	cases := map[string]string{
		`$(say score (5-3))`:              "score ( 5 - 3 )",
		`$(say nested ((deep)) end)`:      "nested ( ( deep ) ) end",
		`$(say hello \:\))`:               "hello :)",
		`$(say smiley \; done)`:           "smiley ; done",
		`$(say what\?)`:                   "what?",
		`$(say escaped \( and \) here)`:   "escaped ( and ) here",
		`$(say backslash \\)`:             `backslash \`,
		`%(mood \:\)) %(mood)`:            ":)",
		`$(say "quoted :) here")`:         "quoted :) here",
		`$(noop %(a 1) %(a 2)) %(a)`:      "2",
		`$(say hello world) tail`:         "hello world tail",
		`$(say ¡hola, señor! 🎉)`:          "¡hola, señor! 🎉",
		`$(missing.fn x)`:                 "[Unknown function: missing.fn]",
		`*(^(sumiso) ? : %(sumiso 42))`:   "",
		`*("ÉCOLE" == "école" ? sí : no)`: "sí",
		`*(Ñandú ~= DÚ ? y : n)`:          "y",
	}
	for src, want := range cases {
		ec := NewExecutionContext()
		ec.Variables["sumiso"] = "17"
		if got := te.run(t, src, ec); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
		if src == `*(^(sumiso) ? : %(sumiso 42))` && ec.Variables["sumiso"] != "17" {
			t.Error("empty consequent must not run the alternate")
		}
	}
	if err := te.Parse(`$(say unbalanced (oops)`).Error; !strings.Contains(strings.ToLower(err), "unclosed") {
		t.Errorf("unbalanced error = %q", err)
	}
}

func TestArraysAndArithmetic(t *testing.T) {
	te := newTestEngine(t, Options{})
	withItems := func() *ExecutionContext {
		ec := NewExecutionContext()
		ec.Variables["items"] = `["a","b","c"]`
		return ec
	}
	cases := map[string]string{
		`%[apple, banana, cherry][1]`: "banana",
		`%[a, b][].length`:            "2",
		`%[x, y, z][-1]`:              "z",
		`%[1,2,3]`:                    "1,2,3",
		`*(%[1,2,3][].length * 1.5)`:  "4.5",
		`%(items[-1])`:                "c",
		`%(items[-3])`:                "a",
		`%(items[-4])`:                "",
		`%(items[*(1+1)])`:            "c",
		`^(items[-1])`:                "true",
		`^(items[-9])`:                "false",
		`%del(items[-1]) %(items[])`:  `["a","b"]`,
		`%(items[-1] ZZZ) %(items[])`: `["a","b","ZZZ"]`,
		`%(items[] ñ🎉) %(items[])`:    `["a","b","c","ñ🎉"]`,
		`%(items[].length)`:           "3",
		`%del(items[1]) %(items[])`:   `["a","c"]`,
		`%del(items[]) %(items[])`:    "[]",
		`*(5.5 > 5 ? "yes" : "no")`:   "yes",
		`*(1.5 + 2.25)`:               "3.75",
		`*(5abc == 5 ? "yes" : "no")`: "no",
		`*(5 == 5.0 ? "yes" : "no")`:  "yes",
		`*(10 / 0)`:                   "0",
		`*(10 / 3)`:                   "3.333333",
		`*(0.1 + 0.2)`:                "0.3",
		`%(items[random])`:            "a",
		`%(responses[] r1) %(responses[]) ^(responses[0])`: `["r1"] true`,
	}
	for src, want := range cases {
		if got := te.run(t, src, withItems()); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
}

func TestLoops(t *testing.T) {
	te := newTestEngine(t, Options{})
	items := NewExecutionContext()
	items.Variables["items"] = `["a","b","c"]`
	if got := te.run(t, `*(for #item in %(items[]) { %(out[] #item) }) %(out[])`, items); got != `["a","b","c"]` {
		t.Errorf("foreach = %q", got)
	}
	words := NewExecutionContext()
	words.Variables["items"] = `["uno","dós","三","🎉"]`
	if got := te.run(t, `*(for #w in %(items[]) { %(out[] #w) }) %(out[])`, words); got != `["uno","dós","三","🎉"]` {
		t.Errorf("multibyte foreach = %q", got)
	}
	cases := map[string]string{
		`*(for #i = 0; #i < 3; #i++ { %(out[] #i) }) %(out[])`:                               `["0","1","2"]`,
		`*(for #i = 0; #i < 5; #i++ { *(#i == 2 ? $(continue) : "") %(out[] #i) }) %(out[])`: `["0","1","3","4"]`,
		`*(for #i = 0; #i < 6; #i++ { *(#i == 3 ? $(break) : "") %(out[] #i) }) %(out[])`:    `["0","1","2"]`,
		`*(for #i = 0; #i < 40; #i++ { %(out[] #i) }) %(out[].length)`:                       "25",
		`#count`:                           "#count",
		`%del(count) %(count)`:             "",
		`%del(nonexistent) %(nonexistent)`: "",
	}
	for src, want := range cases {
		ec := NewExecutionContext()
		ec.Variables["count"] = "42"
		if got := te.run(t, src, ec); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
	pro := NewExecutionContext()
	pro.UserPlan = PlanPro
	if got := te.run(t, `*(for #i = 0; #i < 400; #i++ { %(out[] #i) }) %(out[].length)`, pro); got != "100" {
		t.Errorf("pro iterations = %q", got)
	}
	premium := NewExecutionContext()
	premium.UserPlan = PlanPremium
	if got := te.run(t, `*(for #i = 0; #i < 2; #i++ { *(for #j = 0; #j < 2; #j++ { *(for #k = 0; #k < 2; #k++ { %(out[] x) }) }) }) %(out[].length)`, premium); got != "8" {
		t.Errorf("premium depth 3 = %q", got)
	}
}

func TestPermissionGate(t *testing.T) {
	reg := testRegistry(t)
	ran := 0
	if err := reg.Register("test.gated7", func(*Call) (Value, error) { ran++; return "ran-ok", nil }, &Metadata{MinUserLevel: 7}); err != nil {
		t.Fatal(err)
	}
	te := newTestEngine(t, Options{Functions: reg})
	for _, c := range []struct {
		level int
		skip  bool
		want  string
	}{{1, false, "Error: permission denied"}, {7, false, "ran-ok"}, {1, true, "ran-ok"}, {10, true, "ran-ok"}} {
		ec := NewExecutionContext()
		ec.UserLevel, ec.SkipFunctionPermissions = c.level, c.skip
		if got := te.run(t, `$(test.gated7)`, ec); !strings.HasPrefix(got, c.want) {
			t.Errorf("level %d skip %v = %q", c.level, c.skip, got)
		}
	}
	if ran != 3 {
		t.Errorf("handler ran %d times, want 3", ran)
	}
	msg := PermissionDeniedMessage("set.game", 8, 1)
	if !strings.HasPrefix(msg, "Error: permission denied - 'set.game' requires editor permissions (userlevel 8)") {
		t.Error(msg)
	}
	if reg.Register("timer", func(*Call) (Value, error) { return "", nil }, nil) == nil {
		t.Error("timer must be reserved")
	}
	if reg.Register("bad name", func(*Call) (Value, error) { return "", nil }, nil) == nil {
		t.Error("names must be parseable")
	}
}

func TestFunctionFailuresAbortRun(t *testing.T) {
	reg := testRegistry(t)
	boom := errors.New("provider down")
	_ = reg.Register("fail", func(*Call) (Value, error) { return nil, boom }, nil)
	_ = reg.Register("goal", func(*Call) (Value, error) { return nil, ErrRequiredGoalContribution }, nil)
	_ = reg.Register("panics", func(*Call) (Value, error) { panic("kaboom") }, nil)
	te := newTestEngine(t, Options{Functions: reg})
	for src, want := range map[string]error{`a $(fail) b`: boom, `$(goal)`: ErrRequiredGoalContribution} {
		_, err := te.Evaluate(context.Background(), te.Parse(src).AST, NewExecutionContext())
		var fe *FunctionError
		if !errors.Is(err, want) || !errors.As(err, &fe) {
			t.Errorf("%s: err = %v", src, err)
		}
	}
	_, err := te.Evaluate(context.Background(), te.Parse(`$(panics)`).AST, NewExecutionContext())
	if err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Errorf("panic err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := te.Evaluate(ctx, te.Parse(`$(say x)`).AST, NewExecutionContext()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled err = %v", err)
	}
}

func TestCountThroughContext(t *testing.T) {
	te := newTestEngine(t, Options{})
	ec := NewExecutionContext()
	ec.Count = 4
	res, err := te.Evaluate(context.Background(), te.Parse(`$(count 2) $(count 1)`).AST, ec)
	if err != nil {
		t.Fatal(err)
	}
	if res.Context.Count != 7 || !res.Context.CountModified {
		t.Errorf("count = %v modified %v", res.Context.Count, res.Context.CountModified)
	}
}

func TestRenderTemplates(t *testing.T) {
	te := newTestEngine(t, Options{})
	out, err := te.Render(context.Background(), `Hola %(n Ana)$(say ñ) – $(say %(n)) \$(say no) $(say x`, NewExecutionContext())
	if err != nil {
		t.Fatal(err)
	}
	want := `Hola ñ – Ana \$(say no) [Parse error: Unclosed expression]`
	if out.Text != want {
		t.Errorf("render\n got %q\nwant %q", out.Text, want)
	}
	if got := UnescapeRenderedText(out.Text); !strings.Contains(got, " $(say no) ") {
		t.Errorf("unescape = %q", got)
	}
}
