// Package commands composes the cron AST engine, providers and delivery.
// Each worker keeps one client for its lifetime and closes it before exit.
package commands

import (
	"context"
	"errors"
	"math/rand/v2"

	"dimacron/internal/ast"
	"dimacron/internal/ast/functions"
	"dimacron/internal/ast/state"
	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
)

type Client struct {
	Engine   *ast.Engine
	Delivery *ast.Delivery
	Activity ast.ActivityRecorder
	env      *core.Env
	twitch   *twitch.Client
	quota    *state.Quota
	repo     repository
	log      *recorder
	triggers triggerGrowth
	restore  *moderatorRestore
	send     func(context.Context, string, string, string) twitch.ChatResult
	account  func(context.Context, string) (*twitch.Account, error)
}

func New(env *core.Env) (*Client, error) {
	tw := twitch.New(env)
	client := &Client{
		env: env, twitch: tw, account: tw.Account, send: tw.SendChatMessage,
		quota: state.New(env), repo: storage{env}, log: newRecorder(env),
		triggers: triggerGrowth{env: env},
	}
	client.Activity = client.log
	groups := functions.Groups(functions.Deps{
		Env: env, Twitch: tw, Billing: billing.New(env), Rand: rand.IntN,
		Chat: client, Activity: client.log, Growth: &client.triggers,
	})
	registry := ast.NewRegistry()
	if err := registry.RegisterGroups(groups...); err != nil {
		client.log.cancel()
		return nil, err
	}
	engine, err := ast.NewEngine(env, ast.Options{Functions: registry, Viewers: client})
	if err != nil {
		client.log.cancel()
		return nil, err
	}
	client.attachRestore()
	client.Engine = engine
	client.Delivery = &ast.Delivery{Send: client, Execute: client, Activity: client.Activity, Log: env.Log, Clock: env.Clock}
	return client, nil
}

// Close stops the restore loop before draining activity and growth. All
// three can finish in parallel within the worker's shutdown deadline.
func (c *Client) Close(ctx context.Context) error {
	worker := c.stopRestore()
	producer := c.triggers.stop()
	var done chan error
	if producer != nil {
		done = make(chan error, 1)
		go func() { done <- producer.Close(ctx) }()
	}
	err := c.log.close(ctx)
	if worker != nil {
		err = errors.Join(err, worker.WaitContext(ctx))
	}
	if done != nil {
		err = errors.Join(err, <-done)
	}
	return err
}

func (c *Client) loadChannel(ctx context.Context, channelID string, plan ast.Plan) (*ast.Streamer, ast.VariableStore, error) {
	owner, err := c.account(ctx, channelID)
	// TwitchStreamers logs failed reads and returns null. Preserve that
	// fallback (Free unless the caller supplied a plan), but honor shutdown.
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		owner = nil
	}
	var streamer *ast.Streamer
	if owner != nil {
		streamer = &ast.Streamer{ID: owner.ID, Name: owner.Name, Plan: ast.ParsePlan(owner.PlanTier)}
		if plan == "" {
			plan = streamer.Plan
		}
	}
	return streamer, c.quota.Store(channelID, string(plan)), nil
}

func (c *Client) SpecialDeps(ctx context.Context, channelID string, plan ast.Plan) (ast.SpecialDeps, error) {
	if c.env.HasArg("--dry-run") {
		return ast.SpecialDeps{}, core.ErrDryRun
	}
	streamer, store, err := c.loadChannel(ctx, channelID, plan)
	if err != nil {
		return ast.SpecialDeps{}, err
	}
	return ast.SpecialDeps{OnSpecial: c.startRestore, Streamer: streamer, Store: store}, nil
}

func (c *Client) RenderSpecial(ctx context.Context, text string, sc ast.SpecialContext) (ast.SpecialResult, error) {
	if c.env.HasArg("--dry-run") {
		return ast.SpecialResult{}, core.ErrDryRun
	}
	return c.Engine.RenderSpecial(ctx, text, sc, ast.SpecialDeps{OnSpecial: c.startRestore, LoadChannel: c.loadChannel})
}
