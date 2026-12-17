// Package commands wires the AST function registry, variable state and engine
// into the single entry point used by cron workers that render or deliver AST
// commands.
package commands

import (
	"errors"

	"dimacron/internal/ast"
	"dimacron/internal/ast/functions"
	"dimacron/internal/ast/state"
	"dimacron/internal/platform"
)

// New builds the AST engine with every baseline function registered, the
// platform-backed AST state store and the engine's default delivery/account
// adapters.
func New(env *platform.Env) (*ast.Engine, error) {
	if env == nil {
		return nil, errors.New("commands: nil platform env")
	}
	registry := ast.NewRegistry()
	if err := functions.RegisterAll(registry, functions.Adapters{Env: env}); err != nil {
		return nil, err
	}
	store := state.New(env)
	engine, err := ast.NewEngine(env, ast.Deps{
		Store:    store,
		Registry: registry,
		Clock:    env.Clock,
		Logger:   env.Log,
	})
	if err != nil {
		return nil, err
	}
	engine.SetEligibleHook(func() {
		functions.ActivateModerationRestore(env)
	})
	return engine, nil
}
