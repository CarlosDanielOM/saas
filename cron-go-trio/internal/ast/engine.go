package ast

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"dimacron/internal/core"
)

// TimerScheduler stores a deferred $(timer) body. ec is the context the
// duration was evaluated in (no effect authority).
type TimerScheduler interface {
	ScheduleTimer(ctx context.Context, seconds float64, body *Node, ec *ExecutionContext) error
}

// Options configure an Engine. Only Functions is required.
type Options struct {
	Functions *Registry
	Syntax    *Syntax
	Cache     CacheStore
	Viewers   ViewerResolver
	Timers    TimerScheduler
	Rand      func(n int) int
	Log       core.Logger
	Clock     core.Clock
}

// Engine parses and evaluates programs. It is safe for concurrent runs
// once composition finished registering functions and syntax.
type Engine struct {
	syntax    *Syntax
	functions *Registry
	cache     CacheStore
	viewers   ViewerResolver
	timers    TimerScheduler
	rand      func(n int) int
	log       core.Logger
	clock     core.Clock
}

// NewEngine builds an engine from process services. It opens nothing.
func NewEngine(env *core.Env, opts Options) (*Engine, error) {
	if opts.Functions == nil {
		return nil, ErrNoFunctions
	}
	e := &Engine{
		syntax:    opts.Syntax,
		functions: opts.Functions,
		cache:     opts.Cache,
		viewers:   opts.Viewers,
		timers:    opts.Timers,
		rand:      opts.Rand,
		log:       opts.Log,
		clock:     opts.Clock,
	}
	if e.syntax == nil {
		e.syntax = NewSyntax()
	}
	if env != nil {
		if e.log == nil {
			e.log = env.Log
		}
		if e.clock == nil {
			e.clock = env.Clock
		}
		if e.cache == nil && env.Redis != nil {
			e.cache = NewRedisCache(env.Redis)
		}
		if e.timers == nil && env.Redis != nil {
			e.timers = NewTimerQueue(env.Redis, e.clock)
		}
	}
	if e.rand == nil {
		e.rand = rand.IntN
	}
	return e, nil
}

// Syntax returns the engine's syntax registry.
func (e *Engine) Syntax() *Syntax { return e.syntax }

// Functions returns the engine's function registry.
func (e *Engine) Functions() *Registry { return e.functions }

// Parse parses a program with the engine syntax.
func (e *Engine) Parse(input string) ParseResult { return e.syntax.Parse(input) }

// Result is an evaluated value and the context it left.
type Result struct {
	Value   Value
	Context *ExecutionContext
}

// Evaluate runs a node. An error means the run aborted (see AST.md).
func (e *Engine) Evaluate(ctx context.Context, n *Node, ec *ExecutionContext) (Result, error) {
	ec.ensure()
	v, out, err := e.eval(ctx, n, ec)
	if out == nil {
		out = ec
	}
	return Result{Value: v, Context: out}, err
}

func (e *Engine) now() time.Time {
	if e.clock != nil {
		return e.clock.Now()
	}
	return time.Now()
}

func (e *Engine) logError(message string, fields core.Fields) {
	if e.log != nil {
		e.log.Error(message, fields)
	}
}

func (e *Engine) logWarn(message string, fields core.Fields) {
	if e.log != nil {
		e.log.Warn(message, fields)
	}
}

func (e *Engine) randomIndex(n int) int {
	if n <= 1 {
		return 0
	}
	i := e.rand(n)
	if i < 0 || i >= n {
		return 0
	}
	return i
}

func (e *Engine) cacheFor(ec *ExecutionContext) CacheStore {
	if ec.Cache != nil {
		return ec.Cache
	}
	return e.cache
}

func panicError(p any) error {
	if err, ok := p.(error); ok {
		return fmt.Errorf("panic: %w", err)
	}
	return fmt.Errorf("panic: %v", p)
}

// invoke runs a handler, converting panics and errors to *FunctionError.
func (e *Engine) invoke(ctx context.Context, entry Entry, args []Value, ec *ExecutionContext) (v Value, err error) {
	defer func() {
		if p := recover(); p != nil {
			v, err = nil, &FunctionError{Name: entry.Name, Err: panicError(p)}
		}
	}()
	v, err = entry.Handler(&Call{Ctx: ctx, Name: entry.Name, Args: args, Exec: ec, Engine: e})
	if err != nil {
		return nil, &FunctionError{Name: entry.Name, Err: err}
	}
	return v, nil
}
