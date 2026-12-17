package commands

import (
	"context"
	"sync"

	"dimacron/internal/ast/functions"
	"dimacron/internal/core"
	"dimacron/internal/growth"
)

type growthProducer interface {
	functions.GrowthRecorder
	Close(context.Context) error
}

// Triggers and AI share the worker's producer by Env. Acquire it on first
// use since even closing an unused producer can write health.
type triggerGrowth struct {
	env      *core.Env
	mu       sync.Mutex
	producer growthProducer
	closed   bool
}

func (g *triggerGrowth) RecordTriggerSent(channel, source string) {
	g.record(channel, func(p functions.GrowthRecorder) {
		p.RecordTriggerSent(channel, source)
	})
}

func (g *triggerGrowth) RecordAIRequested(channel, requestID string) {
	if requestID == "" {
		return
	}
	g.record(channel, func(p functions.GrowthRecorder) {
		p.RecordAIRequested(channel, requestID)
	})
}

func (g *triggerGrowth) RecordAIAnswered(channel, requestID string, tokens, credits int64) {
	if requestID == "" {
		return
	}
	g.record(channel, func(p functions.GrowthRecorder) {
		p.RecordAIAnswered(channel, requestID, tokens, credits)
	})
}

func (g *triggerGrowth) record(channel string, submit func(functions.GrowthRecorder)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || channel == "" || g.env.HasArg("--dry-run") {
		return
	}
	if g.producer == nil {
		g.producer = growth.New(g.env)
	}
	submit(g.producer)
}

func (g *triggerGrowth) stop() growthProducer {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	return g.producer
}
