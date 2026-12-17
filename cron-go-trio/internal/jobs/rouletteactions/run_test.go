package rouletteactions

import (
	"context"
	"slices"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/roulette"
)

func TestWinnerContext(t *testing.T) {
	arg := "$(sideeffect)"
	job := roulette.WinnerAction{RouletteID: "wheel", DrawID: "draw", ItemID: "item", Label: "✨", Actor: &roulette.Actor{UserID: "9", Argument: &arg}}
	sc := winnerContext("7", job, &ast.Streamer{Name: "owner", Plan: ast.PlanPremium})
	if sc.UserPlan != ast.PlanPremium || *sc.UserLevel != 10 || !sc.LiteralArguments || sc.Argument != "$(sideeffect)" || sc.ScopeType != "roulette" || sc.ScopeName != "wheel" || sc.Variables["roulette_item"] != "✨" || sc.EventData["chatter_user_id"] != "9" {
		t.Fatal(sc)
	}
	job.Actor.UserID = ""
	sc = winnerContext("7", job, nil)
	if sc.Argument != "" || sc.UserPlan != ast.PlanFree || sc.EventData["chatter_user_id"] != "7" {
		t.Fatal(sc)
	}
}

type winnerDelivery struct {
	calls  []string
	reject bool
}

func (d *winnerDelivery) Send(_ context.Context, id, text string, _ ast.ChatDelivery) (ast.SendResult, error) {
	d.calls = append(d.calls, id+":"+text)
	return ast.SendResult{Error: d.reject}, nil
}

func (d *winnerDelivery) ExecuteReference(_ context.Context, r ast.CommandReferenceRequest) (ast.ReferenceResult, error) {
	d.calls = append(d.calls, r.CommandName)
	return ast.ReferenceResult{Message: "ok"}, nil
}

func TestWinnerDeliveryOrderAndSuppression(t *testing.T) {
	engine, err := ast.NewEngine(nil, ast.Options{Functions: ast.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	job := roulette.WinnerAction{Source: "🎁 #(prize)", RouletteID: "wheel"}
	for _, reject := range []bool{false, true} {
		probe := &winnerDelivery{reject: reject}
		delivery := &ast.Delivery{Send: probe, Execute: probe}
		err := deliverWinner(t.Context(), "7", job, ast.SpecialDeps{}, engine, delivery)
		want := []string{"7:🎁", "prize", "7:ok"}
		if reject {
			want = want[:1]
		}
		if (err != nil) != reject || !slices.Equal(probe.calls, want) {
			t.Fatal(err, probe.calls)
		}
	}
}
