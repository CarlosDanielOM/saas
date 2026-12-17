package ast

import (
	"errors"
	"fmt"
)

var (
	// ErrRequiredGoalContribution: a durable EventSub action failed before its
	// goal contribution was journaled. Goal functions return it (wrapped is
	// fine); durable event consumers retry on errors.Is.
	ErrRequiredGoalContribution = errors.New("Required goal contribution could not be journaled")

	// ErrQuotaBusy is returned by a VariableStore when the Free quota lease
	// could not be taken in time. The engine treats it as a refused write.
	ErrQuotaBusy = errors.New("AST variable quota busy")

	// ErrTimerLimit is returned when the pending timer limits are reached.
	ErrTimerLimit = errors.New("Pending timer limit reached")

	// ErrTimerTooLarge is returned when a timer job exceeds 64 KiB.
	ErrTimerTooLarge = errors.New("Timer context exceeds 64 KiB")

	// ErrTimerVersion is returned for a job version other than 1.
	ErrTimerVersion = errors.New("Unsupported AST timer job version")

	// ErrNoFunctions is returned by NewEngine without a function registry.
	ErrNoFunctions = errors.New("ast: Options.Functions is required")

	errEmptyJSON = errors.New("ast: empty JSON")
)

// FunctionError is a handler failure (error or panic) that aborted a run.
type FunctionError struct {
	Name string
	Err  error
}

func (e *FunctionError) Error() string { return fmt.Sprintf("ast function %s: %v", e.Name, e.Err) }

// Unwrap exposes the handler's error.
func (e *FunctionError) Unwrap() error { return e.Err }

// StoreError is a CacheStore or SaveResponses failure that aborted a run.
type StoreError struct {
	Op  string
	Err error
}

func (e *StoreError) Error() string { return fmt.Sprintf("ast %s: %v", e.Op, e.Err) }

// Unwrap exposes the provider error.
func (e *StoreError) Unwrap() error { return e.Err }
