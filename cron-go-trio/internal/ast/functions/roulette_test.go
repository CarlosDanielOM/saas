package functions

import (
	"slices"
	"strings"
	"testing"

	"dimacron/internal/ast"
)

func TestRouletteFunctionContract(t *testing.T) {
	reg := ast.NewRegistry()
	if err := registerRoulette(reg, Deps{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Fields("create delete clear fill add remove update shuffle switch show hide start result") {
		entry, ok := reg.Lookup("roulette." + name)
		want := 7
		if name == "result" {
			want = 1
		}
		if !ok || entry.Metadata.RequiredLevel() != want {
			t.Fatalf("%s metadata", name)
		}
	}
	entry, _ := reg.Lookup("roulette.add")
	result, err := entry.Handler(&ast.Call{})
	if err != nil || result != "Error: roulette.add: Usage: $(roulette.add roulette_id \"item label\" [multiplier] [weight])" {
		t.Fatal(result, err)
	}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "7"
	ec.Argument = strings.Repeat("🐉", 2001)
	result, err = entry.Handler(&ast.Call{Exec: ec, Args: []any{"mywheel", "猫", 1.5}})
	if err != nil || result != "Error: roulette.add: multiplier must be an integer between 1 and 9007199254740991" {
		t.Fatal(result, err)
	}
	a, err := rouletteArgs(&ast.Call{Exec: ec}, "start")
	if err != nil || a.Actor.ArgumentText() != strings.Repeat("🐉", 2000) {
		t.Fatal("argument truncation", err)
	}
}

func TestRouletteListLabels(t *testing.T) {
	labels := rouletteFill([]any{`["  🎉  ",null,["ñ"," "],false,2]`})
	if !slices.Equal(labels, []string{"🎉", "ñ", "false", "2"}) {
		t.Fatal(labels)
	}
	if got := rouletteFill([]any{[]string{"甲", "乙"}, " 丙 "}); !slices.Equal(got, []string{"甲", "乙", "丙"}) {
		t.Fatal(got)
	}
	if got := rouletteFill([]any{"[oops"}); !slices.Equal(got, []string{"[oops"}) {
		t.Fatal(got)
	}
}
