package commands

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type commandsTestClock struct{}

func (commandsTestClock) Now() time.Time { return time.Unix(1700000000, 0).UTC() }
func (commandsTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Unix(1700000000, 0).UTC().Add(d)
	return ch
}
func (commandsTestClock) Sleep(ctx context.Context, _ time.Duration) error {
	return ctx.Err()
}

func TestNewRejectsNilEnv(t *testing.T) {
	engine, err := New(nil)
	if err == nil || engine != nil {
		t.Fatalf("New(nil) = %#v, %v; want nil, error", engine, err)
	}
}

func TestNewBuildsUsableEngine(t *testing.T) {
	env := &platform.Env{
		Name:   "timer",
		Prefix: "timer",
		Vars:   platform.MapVars{},
		Clock:  commandsTestClock{},
	}
	engine, err := New(env)
	if err != nil {
		t.Fatalf("New error = %v", err)
	}
	if engine == nil {
		t.Fatal("New returned nil engine")
	}
	result, err := engine.Execute(context.Background(), ast.Request{
		Mode:   ast.ModeRender,
		Source: `$(upper hola) $(length "ñ😀")`,
		Context: ast.ContextSpec{
			ChannelID: "chan",
			ScopeType: "timer",
		},
	})
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if result.ParsedText != "HOLA 2" {
		t.Fatalf("ParsedText = %q, want %q", result.ParsedText, "HOLA 2")
	}
	res, err := engine.Execute(context.Background(), ast.Request{
		Mode:   ast.ModeParse,
		Source: "unclosed $(",
		Context: ast.ContextSpec{
			ChannelID: "chan",
			ScopeType: "timer",
		},
	})
	if err != nil {
		t.Fatalf("ModeParse error = %v", err)
	}
	if res.ParsedText == "" {
		t.Fatal("ModeParse did not return a parse error string")
	}
}
