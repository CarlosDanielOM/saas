package ast

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"dimacron/internal/platform"
)

func TestEngineEligibleHookLazyAndOneShot(t *testing.T) {
	env := &platform.Env{Clock: newFakeClock()}
	engine, err := NewEngine(env, Deps{
		Store:    newMemStore(),
		Registry: testRegistry(t),
		Accounts: fakeAccounts{},
		Delivery: &recordingDelivery{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	engine.SetEligibleHook(func() { calls.Add(1) })

	// Parse-only and literal delivery never build a special-parser context.
	if _, err := engine.Execute(context.Background(), Request{Mode: ModeParse, Source: "$(upper hi)"}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Execute(context.Background(), Request{
		Mode:    ModeDeliverLiteral,
		Source:  "$(upper hi)",
		Context: ContextSpec{ChannelID: "123"},
	}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("ineligible executions triggered hook: %d", calls.Load())
	}

	// Placeholder resolution errors return before special context creation.
	result, err := engine.Execute(context.Background(), Request{
		Mode:             ModeRender,
		Source:           "&t &p1",
		LiteralArguments: true,
		Context:          ContextSpec{ChannelID: "123", Argument: "one two"},
	})
	if err != nil || result.ParsedText != "[Parser error: cannot create new &pN after &t]" {
		t.Fatalf("placeholder error = %q, %v", result.ParsedText, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("placeholder error triggered hook: %d", calls.Load())
	}

	if result, err = engine.Execute(context.Background(), Request{
		Mode:    ModeRender,
		Source:  "Hola $(upper ñ😀)",
		Context: ContextSpec{ChannelID: "123"},
	}); err != nil || result.ParsedText != "Hola Ñ😀" {
		t.Fatalf("eligible render = %q, %v", result.ParsedText, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("eligible render hook calls = %d, want 1", calls.Load())
	}
	if _, err = engine.Execute(context.Background(), Request{
		Mode:     ModeExecute,
		Source:   "ok",
		Context:  ContextSpec{ChannelID: "123"},
		Delivery: DeliveryOptions{ChatEnabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = engine.RenderCommand(context.Background(), CommandRenderInput{
		ChannelID: "123",
		Command:   &CommandDocument{ID: "cmd", Cmd: "child", Message: "ok", Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("repeated eligible executions hook calls = %d, want 1", calls.Load())
	}
}

func TestEngineDryRunNeverTriggersEligibleHook(t *testing.T) {
	env := &platform.Env{Args: []string{"--dry-run"}, Clock: newFakeClock()}
	engine, err := NewEngine(env, Deps{
		Store:    newMemStore(),
		Registry: testRegistry(t),
		Accounts: fakeAccounts{},
		Delivery: &recordingDelivery{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	engine.SetEligibleHook(func() { calls.Add(1) })
	if _, err := engine.Execute(context.Background(), Request{
		Mode:    ModeRender,
		Source:  "$(upper hi)",
		Context: ContextSpec{ChannelID: "123"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.RenderCommand(context.Background(), CommandRenderInput{
		ChannelID: "123",
		Command:   &CommandDocument{ID: "cmd", Cmd: "child", Message: "ok", Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("dry-run triggered hook %d times", calls.Load())
	}
}

func TestEngineCanceledContextDoesNotTriggerEligibleHook(t *testing.T) {
	env := &platform.Env{Clock: newFakeClock()}
	engine, err := NewEngine(env, Deps{
		Store:    newMemStore(),
		Registry: testRegistry(t),
		Accounts: fakeAccounts{},
		Delivery: &recordingDelivery{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	engine.SetEligibleHook(func() { calls.Add(1) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := engine.Execute(ctx, Request{
		Mode:    ModeRender,
		Source:  "$(upper hi)",
		Context: ContextSpec{ChannelID: "123"},
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Execute error = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("canceled Execute triggered hook %d times", calls.Load())
	}
}
