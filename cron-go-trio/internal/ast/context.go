package ast

import (
	"context"
	"strings"
	"sync"
)

// Plan is a channel plan tier.
type Plan string

const (
	PlanFree    Plan = "free"
	PlanPremium Plan = "premium"
	PlanPro     Plan = "pro"
)

// ParsePlan maps unknown values to Free.
func ParsePlan(s string) Plan {
	switch Plan(s) {
	case PlanPremium, PlanPro:
		return Plan(s)
	}
	return PlanFree
}

// Paid reports premium or pro.
func (p Plan) Paid() bool { return p == PlanPremium || p == PlanPro }

// MaxLoopDepth is the nested loop limit per plan.
func MaxLoopDepth(p Plan) int {
	switch p {
	case PlanPremium:
		return 3
	case PlanPro:
		return 4
	}
	return 2
}

// MaxLoopIterations is the per-loop iteration limit per plan.
func MaxLoopIterations(p Plan) int {
	switch p {
	case PlanPremium:
		return 50
	case PlanPro:
		return 100
	}
	return 25
}

// LoopExit is a pending break or continue.
type LoopExit string

const (
	LoopBreak    LoopExit = "break"
	LoopContinue LoopExit = "continue"
)

// DefaultReferenceBudget is the invocation budget of one command call tree.
const DefaultReferenceBudget = 50

// RefBudget is shared by a command, its references and their references.
type RefBudget struct {
	mu        sync.Mutex
	remaining int
}

// NewRefBudget returns a budget with n invocations.
func NewRefBudget(n int) *RefBudget { return &RefBudget{remaining: n} }

// Remaining returns the invocations left.
func (b *RefBudget) Remaining() int {
	if b == nil {
		return DefaultReferenceBudget
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remaining
}

// take consumes one invocation; false when exhausted.
func (b *RefBudget) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.remaining <= 0 {
		return false
	}
	b.remaining--
	return true
}

// Streamer identifies the channel owner for functions that need it.
type Streamer struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Plan Plan   `json:"-"`
}

// RandomUsers is the $(randomuser) state shared by one run.
type RandomUsers struct {
	mu        sync.Mutex
	selected  map[string]bool
	blacklist *sharedRead
}

// Select marks login as chosen; false if it was already chosen.
func (r *RandomUsers) Select(login string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.selected == nil {
		r.selected = map[string]bool{}
	}
	if r.selected[login] {
		return false
	}
	r.selected[login] = true
	return true
}

// Selected reports whether login was already chosen in this run.
func (r *RandomUsers) Selected(login string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selected[login]
}

// Blacklist loads the channel blacklist once per run.
func (r *RandomUsers) Blacklist(ctx context.Context, load func(context.Context) ([]string, error)) ([]string, error) {
	r.mu.Lock()
	entry := r.blacklist
	if entry == nil {
		entry = &sharedRead{done: make(chan struct{})}
		r.blacklist = entry
		r.mu.Unlock()
		fill(entry, "random user blacklist", func() (any, error) { return load(ctx) })
	} else {
		r.mu.Unlock()
	}
	select {
	case <-entry.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	list, _ := entry.value.([]string)
	return list, entry.err
}

type sharedRead struct {
	done  chan struct{}
	value any
	err   error
}

// fill runs load once for entry, turning a panic into an error.
func fill(entry *sharedRead, name string, load func() (any, error)) {
	defer func() {
		if p := recover(); p != nil {
			entry.value, entry.err = nil, &FunctionError{Name: name, Err: panicError(p)}
		}
		close(entry.done)
	}()
	entry.value, entry.err = load()
}

// Run is the state one command run shares across every copy of its
// context: queued references, responses, memoized reads and random users.
type Run struct {
	mu          sync.Mutex
	references  []CommandReferenceRequest
	reads       map[string]*sharedRead
	responses   []string
	RandomUsers RandomUsers
	// SaveResponses persists Responses after a write; nil is a no-op.
	SaveResponses func(ctx context.Context, responses []string) error
}

// AddReference queues a deferred command reference.
func (r *Run) AddReference(req CommandReferenceRequest) {
	r.mu.Lock()
	r.references = append(r.references, req)
	r.mu.Unlock()
}

// References returns the queued references in authored order.
func (r *Run) References() []CommandReferenceRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]CommandReferenceRequest(nil), r.references...)
}

// TakeReferences drains the queue (delivery runs each reference once).
func (r *Run) TakeReferences() []CommandReferenceRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.references
	r.references = nil
	return out
}

// Responses returns the command's response list.
func (r *Run) Responses() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.responses...)
}

// SetResponses replaces the response list (used when a context is built).
func (r *Run) SetResponses(responses []string) {
	r.mu.Lock()
	r.responses = append([]string(nil), responses...)
	r.mu.Unlock()
}

func (r *Run) appendResponses(values ...string) {
	r.mu.Lock()
	r.responses = append(r.responses, values...)
	r.mu.Unlock()
}

func (r *Run) setResponse(index int, value string) {
	r.mu.Lock()
	if index >= 0 && index < len(r.responses) {
		r.responses[index] = value
	}
	r.mu.Unlock()
}

func (r *Run) saveResponses(ctx context.Context) error {
	if r.SaveResponses == nil {
		return nil
	}
	if err := r.SaveResponses(ctx, r.Responses()); err != nil {
		return &StoreError{Op: "save responses", Err: err}
	}
	return nil
}

// readCount counts memoized reads whose key starts with prefix.
func (r *Run) readCount(prefix string) (all, matching int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.reads {
		if strings.HasPrefix(key, prefix) {
			matching++
		}
	}
	return len(r.reads), matching
}

func (r *Run) hasRead(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.reads[key]
	return ok
}

// SharedRead memoizes one read per key for the whole run, failures
// included, so e.g. every poll.* function answers from one snapshot.
func (r *Run) SharedRead(ctx context.Context, key string, load func(context.Context) (any, error)) (any, error) {
	r.mu.Lock()
	if r.reads == nil {
		r.reads = map[string]*sharedRead{}
	}
	entry, ok := r.reads[key]
	if !ok {
		entry = &sharedRead{done: make(chan struct{})}
		r.reads[key] = entry
		r.mu.Unlock()
		fill(entry, "shared read "+key, func() (any, error) { return load(ctx) })
	} else {
		r.mu.Unlock()
	}
	select {
	case <-entry.done:
		return entry.value, entry.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ExecutionContext is the state of one evaluation. Copies share the maps
// and Run (like TS spread copies); scalar changes travel through the
// context an evaluation returns.
type ExecutionContext struct {
	Run    *Run
	Effect *Effect
	Budget *RefBudget

	// Store persists *x and **x variables; nil behaves like the TS default
	// hooks (reads empty, writes unconfirmed).
	Store VariableStore
	// Cache overrides the engine CacheStore for #x and ##x variables.
	Cache CacheStore

	Variables            map[string]Value
	Arrays               map[string][]string
	CommandVariables     map[string]string
	UserCommandVariables map[string]string

	BroadcasterID   string
	UserID          string
	UserLogin       string
	UserDisplayName string
	UserPlan        Plan
	UserLevel       int
	// SkipFunctionPermissions is true for streamer-authored AST (TS
	// enforceFunctionPermissions === false). The zero value enforces.
	SkipFunctionPermissions bool
	Authorization           *Authorization

	Argument      string
	Count         float64
	CountModified bool
	EventData     map[string]any
	EventsubData  map[string]any
	ExtraContext  map[string]any
	Streamer      *Streamer

	Platform     string
	ScopeType    string
	ScopeName    string
	ScopeAliases []string
	CommandName  string
	CommandID    string

	VisitedCommands map[string]bool
	CommandRefDepth int
	TimerDepth      int

	LoopExit  LoopExit
	LoopVars  map[string]string
	LoopDepth int
}

// NewExecutionContext returns the TS createExecutionContext defaults.
func NewExecutionContext() *ExecutionContext {
	return &ExecutionContext{
		Run:                  &Run{},
		Budget:               NewRefBudget(DefaultReferenceBudget),
		Variables:            map[string]Value{},
		Arrays:               map[string][]string{},
		CommandVariables:     map[string]string{},
		UserCommandVariables: map[string]string{},
		UserPlan:             PlanFree,
		UserLevel:            1,
		Platform:             "twitch",
		ScopeType:            "command",
		ScopeAliases:         []string{},
		VisitedCommands:      map[string]bool{},
		LoopVars:             map[string]string{},
	}
}

// Clone returns a shallow copy sharing maps, Run and budget.
func (ec *ExecutionContext) Clone() *ExecutionContext {
	c := *ec
	return &c
}

// ensure fills shared fields a hand-built context may lack.
func (ec *ExecutionContext) ensure() {
	if ec.Run == nil {
		ec.Run = &Run{}
	}
	if ec.Budget == nil {
		ec.Budget = NewRefBudget(DefaultReferenceBudget)
	}
	if ec.Variables == nil {
		ec.Variables = map[string]Value{}
	}
	if ec.Arrays == nil {
		ec.Arrays = map[string][]string{}
	}
	if ec.CommandVariables == nil {
		ec.CommandVariables = map[string]string{}
	}
	if ec.UserCommandVariables == nil {
		ec.UserCommandVariables = map[string]string{}
	}
	if ec.Platform == "" {
		ec.Platform = "twitch"
	}
	if ec.UserPlan == "" {
		ec.UserPlan = PlanFree
	}
}

// SharedRead memoizes a read for the whole run (see Run.SharedRead).
func (ec *ExecutionContext) SharedRead(ctx context.Context, key string, load func(context.Context) (any, error)) (any, error) {
	return ec.Run.SharedRead(ctx, key, load)
}

func cloneLoopVars(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
