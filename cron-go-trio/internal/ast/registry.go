package ast

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Surface is a consumer a function matters for.
type Surface string

const (
	SurfaceAction    Surface = "action"
	SurfaceAuthoring Surface = "authoring"
)

// Metadata describes a registered function (the AI catalog source).
type Metadata struct {
	Description  string    `json:"description"`
	Syntax       string    `json:"syntax"`
	Category     string    `json:"category"`
	Examples     []string  `json:"examples"`
	MinUserLevel int       `json:"minUserLevel,omitempty"` // 0 means 1
	Keywords     []string  `json:"keywords,omitempty"`
	Aliases      []string  `json:"aliases,omitempty"`
	AliasOf      string    `json:"aliasOf,omitempty"`
	Legacy       bool      `json:"legacy,omitempty"`
	Deprecated   string    `json:"deprecated,omitempty"`
	Destructive  bool      `json:"destructive,omitempty"`
	PlanTier     Plan      `json:"planTier,omitempty"`
	Surfaces     []Surface `json:"surfaces,omitempty"`
}

// RequiredLevel is MinUserLevel with the default of 1.
func (m *Metadata) RequiredLevel() int {
	if m == nil || m.MinUserLevel < 1 {
		return 1
	}
	return m.MinUserLevel
}

// Call is one function invocation. Args are evaluated left to right.
type Call struct {
	Ctx    context.Context
	Name   string
	Args   []Value
	Exec   *ExecutionContext
	Engine *Engine
}

// Arg returns args[i] as text (undefined and null become empty).
func (c *Call) Arg(i int) string {
	if i < 0 || i >= len(c.Args) {
		return ""
	}
	return Text(c.Args[i])
}

// Joined returns args.join(sep).
func (c *Call) Joined(sep string) string { return JoinArgs(c.Args, sep) }

// Handler implements a function. Return Undefined (nil) for TS undefined.
// An error aborts the run.
type Handler func(call *Call) (Value, error)

// Entry is a registered function.
type Entry struct {
	Name     string
	Handler  Handler
	Metadata *Metadata
}

// Group is one function group, registered by composition in TS order.
type Group struct {
	Name     string
	Register func(*Registry) error
}

// ReservedTimer is evaluated by the engine itself; its body stays lazy.
const ReservedTimer = "timer"

// Registry holds functions. Registration happens during composition;
// lookups are safe from any goroutine.
type Registry struct {
	mu      sync.RWMutex
	order   []string
	entries map[string]*Entry
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{entries: map[string]*Entry{}} }

// Register adds or replaces a function. A nil meta keeps earlier metadata.
func (r *Registry) Register(name string, h Handler, meta *Metadata) error {
	if name == "" || !isFunctionName(name) {
		return fmt.Errorf("ast: invalid function name %q", name)
	}
	if name == ReservedTimer {
		return fmt.Errorf("ast: %q is evaluated by the engine", name)
	}
	if h == nil {
		return fmt.Errorf("ast: nil handler for %q", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[name]
	if !ok {
		entry = &Entry{Name: name}
		r.entries[name] = entry
		r.order = append(r.order, name)
	}
	entry.Handler = h
	if meta != nil {
		m := *meta
		entry.Metadata = &m
	}
	return nil
}

// RegisterGroups registers groups in order and joins their errors.
func (r *Registry) RegisterGroups(groups ...Group) error {
	var errs []error
	for _, g := range groups {
		if g.Register == nil {
			errs = append(errs, fmt.Errorf("ast: group %q has no Register", g.Name))
			continue
		}
		if err := g.Register(r); err != nil {
			errs = append(errs, fmt.Errorf("ast: group %q: %w", g.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Lookup returns a function by name.
func (r *Registry) Lookup(name string) (Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[name]
	if !ok {
		return Entry{}, false
	}
	return *e, true
}

// All returns every function in registration order.
func (r *Registry) All() []Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Entry, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, *r.entries[name])
	}
	return out
}

// isFunctionName matches what the parser can produce: identifiers joined
// by dots.
func isFunctionName(name string) bool {
	start := 0
	for i := 0; i <= len(name); i++ {
		if i == len(name) || name[i] == '.' {
			if !isIdentifier(name[start:i]) {
				return false
			}
			start = i + 1
		}
	}
	return true
}
