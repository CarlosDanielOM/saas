package goals

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/goals"
)

type chat struct {
	text    string
	failure bool
}

func (c *chat) Send(_ context.Context, channel, text string, _ ast.ChatDelivery) (ast.SendResult, error) {
	c.text = text
	return ast.SendResult{Error: c.failure}, nil
}

func TestDeliveryRendersOnlyAST(t *testing.T) {
	sender := &chat{}
	renders := 0
	send := delivery(func(_ context.Context, text string, sc ast.SpecialContext) (ast.SpecialResult, error) {
		renders++
		if sc.ChannelID != "42" || sc.ScopeType != "goal" || sc.ScopeName != "g" || sc.UserPlan != ast.PlanPro || sc.UserLevel == nil || *sc.UserLevel != 10 || !sc.LiteralArguments {
			t.Fatal(sc)
		}
		if text == "bad" {
			return ast.SpecialResult{}, errors.New("render failed")
		}
		return ast.SpecialResult{ParsedText: " 🎉 $(count) "}, nil
	}, &ast.Delivery{Send: sender})
	if err := send(t.Context(), "42", "g", "", goals.Action{Type: "message", Text: "$(count)"}); err != nil || renders != 0 || sender.text != "$(count)" {
		t.Fatal(err, renders, sender.text)
	}
	if err := send(t.Context(), "42", "g", "pro", goals.Action{Type: "ast", Text: "$(user)"}); err != nil || renders != 1 || sender.text != "🎉 $(count)" {
		t.Fatal(err, renders, sender.text)
	}
	sender.failure = true
	if err := send(t.Context(), "42", "g", "", goals.Action{Type: "message", Text: "fail"}); err == nil {
		t.Fatal("send refusal lost")
	}
	if err := send(t.Context(), "42", "g", "pro", goals.Action{Type: "ast", Text: "bad"}); err == nil || sender.text != "fail" {
		t.Fatal("render failure was sent")
	}
}

func TestDryRunWithoutProviders(t *testing.T) {
	var out bytes.Buffer
	if err := Run(t.Context(), &core.Env{Args: []string{"--dry-run"}, Stdout: &out}); err != nil || out.String() != "goals: completion, fixed deadlines and rolling failures\n" {
		t.Fatal(err, out.String())
	}
}
