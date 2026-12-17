package ast

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"dimacron/internal/ast/state"
	"dimacron/internal/platform"
)

// Engine is the AST execution engine. Immutable dependencies are fixed at
// construction; only the lazy eligibility hook keeps one-shot sync state.
type Engine struct {
	env            *platform.Env
	store          state.Store
	registry       *Registry
	delivery       DeliveryAdapter
	accounts       AccountLookup
	clock          platform.Clock
	logger         platform.Logger
	timerScheduler TimerScheduler
	onEligible     func()
	eligibleOnce   sync.Once
}

// NewEngine builds an immutable engine around the supplied dependencies.
func NewEngine(env *platform.Env, deps Deps) (*Engine, error) {
	if env == nil {
		return nil, errors.New("ast: nil platform env")
	}
	registry := deps.Registry
	if registry == nil {
		registry = NewRegistry()
	}
	accounts := deps.Accounts
	if accounts == nil {
		accounts = NewDefaultAccountLookup(env)
	}
	clock := deps.Clock
	if clock == nil {
		clock = env.Clock
	}
	logger := deps.Logger
	if logger == nil {
		logger = env.Log
	}
	engine := &Engine{
		env:            env,
		store:          deps.Store,
		registry:       registry,
		accounts:       accounts,
		clock:          clock,
		logger:         logger,
		timerScheduler: deps.TimerScheduler,
	}
	if deps.Delivery != nil {
		engine.delivery = deps.Delivery
	} else {
		engine.delivery = NewDefaultDelivery(env, deps.Store, accounts, engine, logger)
	}
	return engine, nil
}

// Execute runs one AST request. A non-nil error is reserved for invalid
// requests, cancellation/deadline, or fatal adapter failures; parse,
// permission, function and delivery failures stay in Result.
func (e *Engine) Execute(ctx context.Context, req Request) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	switch req.Mode {
	case ModeParse, ModeRender, ModeExecute, ModeDeliverLiteral:
	default:
		return Result{}, fmt.Errorf("ast: invalid mode %d", req.Mode)
	}

	if req.Mode == ModeParse {
		parsed := Parse(req.Source)
		if parsed.Error != "" {
			return Result{ParsedText: "[Parse error: " + parsed.Error + "]"}, nil
		}
		return Result{}, nil
	}

	if req.Mode == ModeDeliverLiteral {
		result := Result{ParsedText: req.Source, Count: req.Context.Count}
		if e.delivery == nil {
			return result, errors.New("ast: nil delivery adapter")
		}
		delivery, err := e.delivery.Deliver(ctx, req.Context.ChannelID, DeliveryMessage{ParsedText: req.Source}, req.Delivery)
		if err != nil {
			return result, err
		}
		result.Delivery = delivery
		return result, nil
	}

	text, literalVariables, placeholderErr := ResolveArgumentPlaceholders(req.Source, req.Context.Argument, req.LiteralArguments)
	if placeholderErr != "" {
		result := Result{
			ParsedText: "[Parser error: " + placeholderErr + "]",
			Count:      req.Context.Count,
		}
		if req.Mode == ModeExecute {
			if e.delivery == nil {
				return result, errors.New("ast: nil delivery adapter")
			}
			channelID := req.Context.ChannelID
			delivery, err := e.delivery.Deliver(ctx, channelID, DeliveryMessage{ParsedText: result.ParsedText}, req.Delivery)
			if err != nil {
				return result, err
			}
			result.Delivery = delivery
		}
		return result, nil
	}
	e.activateEligible()
	context, err := CreateSpecialContext(ctx, e.accounts, req.Context, literalVariables)
	if err != nil {
		return Result{}, err
	}
	if e.timerScheduler != nil {
		context.TimerScheduler = e.timerScheduler
	}
	rendered, err := e.renderSource(ctx, text, context)
	if err != nil {
		return Result{}, err
	}
	rendered = UnescapeRenderedText(rendered)
	references := make([]CommandRef, len(context.CommandReferences))
	copy(references, context.CommandReferences)
	result := Result{
		ParsedText:        rendered,
		Count:             context.Count,
		CountModified:     context.CountModified,
		CommandReferences: references,
	}
	if req.Mode == ModeExecute {
		if e.delivery == nil {
			return result, errors.New("ast: nil delivery adapter")
		}
		channelID := req.Context.ChannelID
		if channelID == "" {
			channelID = context.BroadcasterID
		}
		delivery, err := e.delivery.Deliver(ctx, channelID, DeliveryMessage{
			ParsedText:        rendered,
			CommandReferences: references,
		}, req.Delivery)
		if err != nil {
			return result, err
		}
		result.Delivery = delivery
	}
	return result, nil
}

// RenderCommand implements CommandRenderer for deferred command references.
func (e *Engine) RenderCommand(ctx context.Context, input CommandRenderInput) (CommandRenderResult, error) {
	if input.Command == nil {
		return CommandRenderResult{}, errors.New("ast: nil command document")
	}
	text, literalVariables, placeholderErr := ResolveArgumentPlaceholders(input.Command.Message, input.Request.Argument, true)
	if placeholderErr != "" {
		return CommandRenderResult{
			ParsedText: "[Parser error: " + placeholderErr + "]",
			Count:      input.Command.Count,
		}, nil
	}
	scopeName := ""
	if input.Command.Activation == "keyword" {
		scopeName = input.ExecutionName
	} else {
		scopeName = input.Command.Cmd
		if scopeName == "" {
			scopeName = input.Request.CommandName
		}
	}
	aliases := make([]string, 0, 1)
	if input.Command.Name != "" {
		aliases = append(aliases, input.Command.Name)
	}
	userLevel := BroadcasterUserLevel
	spec := ContextSpec{
		Platform:      "twitch",
		ChannelID:     input.ChannelID,
		ScopeType:     "command",
		ScopeName:     scopeName,
		ScopeAliases:  aliases,
		EventData:     input.Request.EventData,
		Argument:      input.Request.Argument,
		Count:         input.Command.Count,
		UserLevel:     &userLevel,
		EffectContext: input.EffectContext,
		RefState:      input.Request.State,
	}
	e.activateEligible()
	context, err := CreateSpecialContext(ctx, e.accounts, spec, literalVariables)
	if err != nil {
		return CommandRenderResult{}, err
	}
	if e.timerScheduler != nil {
		context.TimerScheduler = e.timerScheduler
	}
	rendered, err := e.renderSource(ctx, text, context)
	if err != nil {
		return CommandRenderResult{}, err
	}
	rendered = UnescapeRenderedText(rendered)
	references := make([]CommandRef, len(context.CommandReferences))
	copy(references, context.CommandReferences)
	return CommandRenderResult{
		ParsedText:        rendered,
		CommandReferences: references,
		Count:             context.Count,
		CountModified:     context.CountModified,
	}, nil
}

// SetEligibleHook installs the lazy hook invoked once when a request reaches
// special-parser execution outside dry-run. It performs no work itself.
func (e *Engine) SetEligibleHook(hook func()) {
	if e != nil {
		e.onEligible = hook
	}
}

// activateEligible notifies the optional lazy hook once per engine after a
// request has passed parsing/placeholder resolution and is about to build the
// special-parser context. Dry-run environments never trigger side effects.
func (e *Engine) activateEligible() {
	if e == nil || e.onEligible == nil || e.env == nil {
		return
	}
	if platform.HasArg(e.env.Args, "--dry-run") {
		return
	}
	e.eligibleOnce.Do(e.onEligible)
}

// Close cancels and joins the environment's lazy restore loop, if eligible
// execution started one. It is safe to call repeatedly.
func (e *Engine) Close(ctx context.Context) error {
	if e == nil || e.env == nil {
		return nil
	}
	return e.env.CloseRestore(ctx)
}

func (e *Engine) renderSource(ctx context.Context, source string, context *Context) (string, error) {
	segments := ScanSourceSegments(source)
	var output strings.Builder
	run := &evalRun{
		ctx:      ctx,
		env:      e.env,
		store:    e.store,
		registry: e.registry,
		accounts: e.accounts,
		clock:    e.clock,
		logger:   e.logger,
	}
	for _, segment := range segments {
		switch segment.Kind {
		case "text":
			output.WriteString(segment.Text)
		case "unclosed":
			output.WriteString("[Parse error: Unclosed expression]")
			return output.String(), nil
		case "expr":
			parsed := Parse(segment.Source)
			if parsed.Error != "" {
				output.WriteString("[Parse error: " + parsed.Error + "]")
				continue
			}
			value, err := run.eval(parsed.Ast, context)
			if err != nil {
				return "", err
			}
			output.WriteString(jsStringNullish(value))
		}
	}
	return output.String(), nil
}
