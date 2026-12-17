package ast

import (
	"fmt"
	"sync"
)

// Registry holds registered AST functions and their metadata. It is safe for
// concurrent reads; registration is expected before the engine is shared.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]RegisteredFunction
	aliases map[string]string
	order   []string
}

// RegisteredFunction is one registry entry.
type RegisteredFunction struct {
	Name    string
	Handler Handler
	Meta    FunctionMeta
}

// NewRegistry creates an empty function registry.
func NewRegistry() *Registry {
	return &Registry{
		entries: make(map[string]RegisteredFunction),
		aliases: make(map[string]string),
		order:   make([]string, 0),
	}
}

func validFunctionName(name string) bool {
	if name == "" {
		return false
	}
	partStart := true
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if ch == '.' {
			if partStart {
				return false
			}
			partStart = true
			continue
		}
		if partStart {
			if !isIdentStart(ch) {
				return false
			}
			partStart = false
			continue
		}
		if !isIdentPart(ch) {
			return false
		}
	}
	return !partStart
}

// Register adds a function. Re-registering an existing name is an error.
func (r *Registry) Register(name string, handler Handler, meta FunctionMeta) error {
	if r == nil {
		return fmt.Errorf("ast: nil registry")
	}
	if !validFunctionName(name) {
		return fmt.Errorf("ast: invalid function name %q", name)
	}
	if handler == nil {
		return fmt.Errorf("ast: nil handler for function %q", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.entries[name]; exists {
		return fmt.Errorf("ast: function already registered: %s", name)
	}
	meta.Examples = append([]string(nil), meta.Examples...)
	meta.Keywords = append([]string(nil), meta.Keywords...)
	meta.Aliases = append([]string(nil), meta.Aliases...)
	meta.Surfaces = append([]string(nil), meta.Surfaces...)
	r.entries[name] = RegisteredFunction{Name: name, Handler: handler, Meta: meta}
	r.order = append(r.order, name)
	for _, alias := range meta.Aliases {
		if alias != "" && alias != name {
			if _, exists := r.aliases[alias]; !exists {
				r.aliases[alias] = name
			}
		}
	}
	return nil
}

// Lookup resolves a function by name (including metadata aliases). It returns
// the handler, metadata and whether the name exists.
func (r *Registry) Lookup(name string) (Handler, FunctionMeta, bool) {
	if r == nil {
		return nil, FunctionMeta{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if entry, ok := r.entries[name]; ok {
		return entry.Handler, entry.Meta, true
	}
	if target, ok := r.aliases[name]; ok {
		if entry, ok := r.entries[target]; ok {
			return entry.Handler, entry.Meta, true
		}
	}
	return nil, FunctionMeta{}, false
}

// GetMetadata returns the metadata registered for name.
func (r *Registry) GetMetadata(name string) (FunctionMeta, bool) {
	_, meta, ok := r.Lookup(name)
	return meta, ok
}

// Exists reports whether a name is registered.
func (r *Registry) Exists(name string) bool {
	_, _, ok := r.Lookup(name)
	return ok
}

// All returns every registered entry in registration order.
func (r *Registry) All() []RegisteredFunction {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RegisteredFunction, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.entries[name])
	}
	return out
}

// Names returns registered function names in registration order.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// BuildPermissionDeniedMessage returns the exact baseline permission denial
// string for a gated function.
func BuildPermissionDeniedMessage(name string, requiredLevel, actualLevel int) string {
	levelNames := map[int]string{
		7:  "moderator",
		8:  "editor",
		9:  "admin",
		10: "broadcaster",
	}
	requiredName, ok := levelNames[requiredLevel]
	if !ok {
		requiredName = fmt.Sprintf("level %d", requiredLevel)
	}
	return fmt.Sprintf("Error: permission denied - '%s' requires %s permissions (userlevel %d), but the requesting user only has userlevel %d. Do not retry this action; explain to the user that someone with the required role has to do it.",
		name, requiredName, requiredLevel, actualLevel)
}
