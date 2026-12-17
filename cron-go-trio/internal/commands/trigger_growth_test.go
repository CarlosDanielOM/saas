package commands

import (
	"context"
	"slices"
	"testing"

	"dimacron/internal/ast/functions"
	"dimacron/internal/core"
)

type growthCall struct {
	kind, channel, id string
	tokens, credits   int64
}

type growthSpy struct {
	calls []growthCall
}

func (s *growthSpy) RecordTriggerSent(channel, source string) {
	s.calls = append(s.calls, growthCall{"trigger", channel, source, 0, 0})
}

func (s *growthSpy) RecordAIRequested(channel, requestID string) {
	s.calls = append(s.calls, growthCall{"request", channel, requestID, 0, 0})
}

func (s *growthSpy) RecordAIAnswered(channel, requestID string, tokens, credits int64) {
	s.calls = append(s.calls, growthCall{"answer", channel, requestID, tokens, credits})
}

func (s *growthSpy) Close(context.Context) error {
	s.calls = append(s.calls, growthCall{kind: "close"})
	return nil
}

func TestGrowthForwardsUsageAndStopsBeforeDrain(t *testing.T) {
	spy := &growthSpy{}
	g := &triggerGrowth{env: &core.Env{}, producer: spy}
	d := functions.Deps{Growth: g}
	d.Growth.RecordAIRequested("42", "failed")
	d.Growth.RecordAIRequested("42", "answered")
	d.Growth.RecordTriggerSent("42", "chat:message")
	d.Growth.RecordAIAnswered("42", "answered", 123, 7)
	producer := g.stop()
	d.Growth.RecordAIRequested("42", "late")
	d.Growth.RecordAIAnswered("42", "late", 456, 8)
	d.Growth.RecordTriggerSent("42", "chat:late")
	if err := producer.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []growthCall{
		{"request", "42", "failed", 0, 0},
		{"request", "42", "answered", 0, 0},
		{"trigger", "42", "chat:message", 0, 0},
		{"answer", "42", "answered", 123, 7},
		{kind: "close"},
	}
	if !slices.Equal(spy.calls, want) {
		t.Fatalf("growth calls = %+v, want %+v", spy.calls, want)
	}
}
