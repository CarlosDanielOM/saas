package widgets

import (
	"bytes"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
)

func TestDryRunWithoutProviders(t *testing.T) {
	var buf bytes.Buffer
	env := &core.Env{Args: []string{"--dry-run"}, Stdout: &buf}
	if err := Run(t.Context(), env); err != nil || buf.String() != "widgets: durable draws and Twitch poll AST; indexed deadlines\n" {
		t.Fatal(err, buf.String())
	}
}

func TestAuthoredPollAST(t *testing.T) {
	const pack = "dbd-survivor-challenge"
	sc := pollContext("42", pack)
	if !sc.LiteralArguments {
		t.Fatal("poll arguments must stay literal")
	}
	r := ast.NewRegistry()
	calls := 0
	const arg = "DBD: Elige una carta (abc12345);Carta 1/Carta 2/Carta 3/Carta 4/Carta 5;30;100"
	err := r.Register("start.poll", func(c *ast.Call) (ast.Value, error) {
		calls++
		ec := c.Exec
		if len(c.Args) != 1 || c.Arg(0) != arg || ec.ScopeName != pack || ec.ScopeType != "widgets" || ec.UserLevel != 10 || ec.UserPlan != ast.PlanPro || ec.BroadcasterID != "42" || ec.Authorization.Origin != "authored" || ec.Effect != nil {
			t.Fatalf("unexpected poll context or arguments %v %+v", c.Args, ec)
		}
		return "", nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := ast.NewEngine(nil, ast.Options{Functions: r, Cache: ast.NewMemoryCache(nil)})
	if err != nil {
		t.Fatal(err)
	}
	result, err := engine.RenderSpecial(t.Context(), `$(start.poll "`+arg+`")`, sc, ast.SpecialDeps{})
	if err != nil || result.ParsedText != "" || calls != 1 {
		t.Fatal(err, result, calls)
	}
}
