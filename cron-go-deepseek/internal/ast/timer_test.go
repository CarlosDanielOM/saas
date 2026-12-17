package ast

import (
	"context"
	"testing"

	"dimacron/internal/platform"
)

func TestTimerAssignmentDurationMutatesButNeverSchedules(t *testing.T) {
	registry := testRegistry(t)
	clock := newFakeClock()
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	scheduled := 0
	scheduler := func(context.Context, AstTimerJob, []byte) error {
		scheduled++
		return nil
	}
	engine, err := NewEngine(&platform.Env{Clock: clock}, Deps{
		Store: newMemStore(), Registry: registry, Accounts: accounts,
		Delivery: &recordingDelivery{}, Clock: clock, TimerScheduler: scheduler,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := engine.Execute(context.Background(), Request{
		Mode:   ModeRender,
		Source: `$(timer %(seconds 7) hi) %(seconds)`,
		Context: ContextSpec{
			ChannelID: "123",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "timer: seconds must be between 1 and 604800 7"
	if result.ParsedText != want || scheduled != 0 {
		t.Fatalf("timer = %q scheduled=%d, want %q / 0", result.ParsedText, scheduled, want)
	}

	ctx := NewContext()
	ctx.BroadcasterID = "123"
	ctx.TimerScheduler = func(context.Context, AstTimerJob, []byte) error {
		t.Fatal("assignment duration scheduled a timer")
		return nil
	}
	parsed := Parse(`$(timer %(seconds 7) hi)`)
	if parsed.Error != "" {
		t.Fatalf("Parse error = %q", parsed.Error)
	}
	value, err := EvaluateNode(context.Background(), parsed.Ast, &Call{Env: &platform.Env{Clock: clock}, Context: ctx}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if value != "timer: seconds must be between 1 and 604800" || jsString(ctx.Variables["seconds"]) != "7" {
		t.Fatalf("value = %#v seconds = %#v", value, ctx.Variables["seconds"])
	}
}
