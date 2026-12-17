package ast

import (
	"context"
	"time"

	"dimacron/internal/ast/state"
	"dimacron/internal/platform"
)

// Plan is the streamer's billing plan. It is the state package's plan type so
// the state store, functions and engine all speak the same type.
type Plan = state.Plan

const (
	PlanFree    Plan = "free"
	PlanPremium Plan = "premium"
	PlanPro     Plan = "pro"
)

// Mode selects how Execute treats the request source.
type Mode uint8

const (
	ModeParse          Mode = iota // tokenize/parse only; returns parse error, never evaluates
	ModeRender                     // parse + evaluate; no outer chat send
	ModeExecute                    // parse + evaluate + deliver outer message and command refs
	ModeDeliverLiteral             // deliver Source literally; no parser, no refs
)

// ContextSpec is the caller-supplied AST execution context description.
type ContextSpec struct {
	Platform      string
	ChannelID     string
	ScopeType     string
	ScopeName     string
	ScopeAliases  []string
	EventData     map[string]any
	EventsubData  map[string]any
	Argument      string
	Count         int
	Variables     map[string]string
	UserPlan      Plan
	UserLevel     *int
	ExtraContext  map[string]any
	EffectContext *EffectContext // verified ingress only
	RefState      *RefState
}

// Request is one Engine execution request.
type Request struct {
	Mode             Mode
	Source           string
	Context          ContextSpec
	LiteralArguments bool
	Delivery         DeliveryOptions
}

// DeliveryOptions controls outer chat delivery and records its provenance.
type DeliveryOptions struct {
	ChatEnabled   bool
	Origin        string
	ReferencePath string
	Actor         Actor
}

// Actor is the chatter a message answers.
type Actor struct {
	ID    string
	Login string
	Name  string
}

// DeliveryResult describes one delivery attempt (outer message plus refs).
type DeliveryResult struct {
	Attempted bool
	Error     bool
	Message   string
	Type      string
	Status    int
	Sent      int
}

// Result is the Engine execution result.
type Result struct {
	ParsedText        string
	Count             int
	CountModified     bool
	CommandReferences []CommandRef
	Delivery          DeliveryResult
}

// Deps are the Engine dependencies. Nil optional adapters get the defaults.
type Deps struct {
	Store    state.Store
	Registry *Registry
	Delivery DeliveryAdapter
	Accounts AccountLookup
	Clock    platform.Clock
	Logger   platform.Logger
	// TimerScheduler is an optional offline hook; production uses Redis.
	TimerScheduler TimerScheduler
}

// AccountInfo is the channel account data the AST and default command
// executor need (plan fallback, streamer name, keyword cooldown minimum).
type AccountInfo struct {
	ID       string
	Name     string
	PlanTier Plan
}

// AccountLookup resolves a Twitch channel's account information.
type AccountLookup interface {
	GetTwitchAccount(ctx context.Context, channelID string) (*AccountInfo, error)
}

// Value is any AST function result value. Functions normally return strings;
// array literals evaluate to []string.
type Value = any

// Handler is an AST function implementation.
type Handler func(ctx context.Context, call *Call, args []Value) (Value, error)

// Call is the runtime context passed to a registered AST function.
type Call struct {
	Env     *platform.Env
	Context *Context
	Store   state.Store
}

// FunctionMeta is the self-describing metadata attached to a registered AST
// function. Fields mirror the TypeScript FunctionMetadata shape.
type FunctionMeta struct {
	Description  string
	Syntax       string
	Category     string
	Examples     []string
	MinUserLevel int
	Keywords     []string
	Aliases      []string
	AliasOf      string
	Legacy       bool
	Deprecated   string
	Destructive  bool
	PlanTier     Plan
	Surfaces     []string
}

// RequiredLevel returns the permission level required to call a function
// with this metadata (1 when unspecified).
func (m FunctionMeta) RequiredLevel() int {
	if m.MinUserLevel <= 0 {
		return 1
	}
	return m.MinUserLevel
}

// NodeType is the AST node discriminator.
type NodeType string

const (
	NodeRoot         NodeType = "root"
	NodeSetVar       NodeType = "setVar"
	NodeGetVar       NodeType = "getVar"
	NodeDeleteVar    NodeType = "deleteVar"
	NodeFunction     NodeType = "function"
	NodeLiteral      NodeType = "literal"
	NodeCustom       NodeType = "custom"
	NodeExists       NodeType = "exists"
	NodeBinary       NodeType = "binary"
	NodeUnary        NodeType = "unary"
	NodeTernary      NodeType = "ternary"
	NodeTemplate     NodeType = "template"
	NodeArrayLiteral NodeType = "arrayLiteral"
	NodeCommandRef   NodeType = "commandRef"
	NodeLoopVar      NodeType = "loopVar"
	NodeLoopAssign   NodeType = "loopAssign"
	NodeForLoop      NodeType = "forLoop"
)

// VariableStorage is where an AST variable lives.
type VariableStorage string

const (
	StorageMemory    VariableStorage = "memory"
	StorageCache     VariableStorage = "cache"
	StorageCacheUser VariableStorage = "cacheUser"
	StorageDB        VariableStorage = "db"
	StorageDBUser    VariableStorage = "dbUser"
)

// LoopExit is the loop control state set by break/continue.
const (
	LoopExitNone     = ""
	LoopExitBreak    = "break"
	LoopExitContinue = "continue"
)

// TemplateSegment is one text or expression segment of a quoted template.
type TemplateSegment struct {
	Type  string `json:"type"` // "text" or "expr"
	Value string `json:"value,omitempty"`
	Node  Node   `json:"node,omitempty"`
}

// ArrayAccessor is the optional trailing accessor on variables, arrays and
// literals. Type is array, index, random, length, append, setIndex, remove or
// clear.
type ArrayAccessor struct {
	Type  string `json:"type"`
	Index Node   `json:"index,omitempty"`
}

// Node is a parsed AST node.
type Node interface {
	Kind() NodeType
}

type RootNode struct {
	Type     NodeType `json:"type"`
	Children []Node   `json:"children"`
}

func (n *RootNode) Kind() NodeType { return NodeRoot }

type SetVarNode struct {
	Type         NodeType        `json:"type"`
	Name         string          `json:"name"`
	Storage      VariableStorage `json:"storage"`
	Value        Node            `json:"value"`
	Accessor     *ArrayAccessor  `json:"accessor,omitempty"`
	UserSelector Node            `json:"userSelector,omitempty"`
}

func (n *SetVarNode) Kind() NodeType { return NodeSetVar }

type GetVarNode struct {
	Type         NodeType        `json:"type"`
	Name         string          `json:"name"`
	Storage      VariableStorage `json:"storage"`
	Accessor     *ArrayAccessor  `json:"accessor,omitempty"`
	UserSelector Node            `json:"userSelector,omitempty"`
}

func (n *GetVarNode) Kind() NodeType { return NodeGetVar }

type ExistsNode struct {
	Type         NodeType        `json:"type"`
	Name         string          `json:"name"`
	Storage      VariableStorage `json:"storage"`
	Accessor     *ArrayAccessor  `json:"accessor,omitempty"`
	UserSelector Node            `json:"userSelector,omitempty"`
}

func (n *ExistsNode) Kind() NodeType { return NodeExists }

type DeleteVarNode struct {
	Type         NodeType        `json:"type"`
	Name         string          `json:"name"`
	Storage      VariableStorage `json:"storage"`
	Accessor     *ArrayAccessor  `json:"accessor,omitempty"`
	UserSelector Node            `json:"userSelector,omitempty"`
}

func (n *DeleteVarNode) Kind() NodeType { return NodeDeleteVar }

type CommandRefNode struct {
	Type        NodeType `json:"type"`
	CommandName string   `json:"commandName"`
	Args        []Node   `json:"args"`
}

func (n *CommandRefNode) Kind() NodeType { return NodeCommandRef }

type LoopVarNode struct {
	Type NodeType `json:"type"`
	Name string   `json:"name"`
}

func (n *LoopVarNode) Kind() NodeType { return NodeLoopVar }

type LoopAssignNode struct {
	Type     NodeType `json:"type"`
	Name     string   `json:"name"`
	Operator string   `json:"operator"`
	Value    Node     `json:"value,omitempty"`
}

func (n *LoopAssignNode) Kind() NodeType { return NodeLoopAssign }

type FunctionNode struct {
	Type NodeType `json:"type"`
	Name string   `json:"name"`
	Args []Node   `json:"args"`
}

func (n *FunctionNode) Kind() NodeType { return NodeFunction }

type BinaryExpressionNode struct {
	Type     NodeType `json:"type"`
	Operator string   `json:"operator"`
	Left     Node     `json:"left"`
	Right    Node     `json:"right"`
}

func (n *BinaryExpressionNode) Kind() NodeType { return NodeBinary }

type UnaryExpressionNode struct {
	Type     NodeType `json:"type"`
	Operator string   `json:"operator"`
	Argument Node     `json:"argument"`
}

func (n *UnaryExpressionNode) Kind() NodeType { return NodeUnary }

type TernaryExpressionNode struct {
	Type       NodeType `json:"type"`
	Test       Node     `json:"test"`
	Consequent Node     `json:"consequent"`
	Alternate  Node     `json:"alternate"`
}

func (n *TernaryExpressionNode) Kind() NodeType { return NodeTernary }

type TemplateNode struct {
	Type     NodeType          `json:"type"`
	Segments []TemplateSegment `json:"segments"`
}

func (n *TemplateNode) Kind() NodeType { return NodeTemplate }

type LiteralNode struct {
	Type  NodeType `json:"type"`
	Value string   `json:"value"`
}

func (n *LiteralNode) Kind() NodeType { return NodeLiteral }

type ArrayLiteralNode struct {
	Type     NodeType       `json:"type"`
	Items    []Node         `json:"items"`
	Accessor *ArrayAccessor `json:"accessor,omitempty"`
}

func (n *ArrayLiteralNode) Kind() NodeType { return NodeArrayLiteral }

type ForLoopNode struct {
	Type      NodeType `json:"type"`
	LoopVar   string   `json:"loopVar"`
	Mode      string   `json:"mode"`
	Init      Node     `json:"init,omitempty"`
	Condition Node     `json:"condition,omitempty"`
	Update    Node     `json:"update,omitempty"`
	Iterable  Node     `json:"iterable,omitempty"`
	Body      []Node   `json:"body"`
}

func (n *ForLoopNode) Kind() NodeType { return NodeForLoop }

type CustomNode struct {
	Type       NodeType `json:"type"`
	CustomType string   `json:"customType"`
	Data       any      `json:"data"`
}

func (n *CustomNode) Kind() NodeType { return NodeCustom }

// RefBudget is the shared invocation budget of one command call tree.
type RefBudget struct {
	Remaining int `json:"remaining"`
}

// RefState is the command-reference recursion state shared across a call tree.
type RefState struct {
	VisitedCommands  map[string]struct{}
	CommandRefDepth  int
	CommandRefBudget *RefBudget
	TimerDepth       int
}

// Clone returns a copy with a cloned visited set; the budget remains shared.
func (r *RefState) Clone() *RefState {
	if r == nil {
		return nil
	}
	clone := &RefState{
		VisitedCommands:  make(map[string]struct{}, len(r.VisitedCommands)),
		CommandRefDepth:  r.CommandRefDepth,
		CommandRefBudget: r.CommandRefBudget,
		TimerDepth:       r.TimerDepth,
	}
	for key := range r.VisitedCommands {
		clone.VisitedCommands[key] = struct{}{}
	}
	if clone.CommandRefBudget == nil {
		clone.CommandRefBudget = &RefBudget{Remaining: 50}
	}
	return clone
}

// UserIdentity is a role identity (legacy level plus additive role tags).
type UserIdentity struct {
	Level  int      `json:"level"`
	Tags   []string `json:"tags"`
	UserID string   `json:"userId,omitempty"`
	Login  string   `json:"login,omitempty"`
}

// HasTag reports whether the identity has a role tag.
func (u UserIdentity) HasTag(tag string) bool {
	for _, item := range u.Tags {
		if item == tag {
			return true
		}
	}
	return false
}

// Authorization is the explicit AST execution authorization context.
type Authorization struct {
	Origin      string        `json:"origin"`
	AuditOrigin string        `json:"auditOrigin,omitempty"`
	Identity    *UserIdentity `json:"identity,omitempty"`
}

// CommandExecutionAuthorization is the authorization used for custom command
// reference execution.
type CommandExecutionAuthorization struct {
	Origin   string       `json:"origin"`
	Identity UserIdentity `json:"identity"`
}

// CommandRef is a deferred command invocation produced by #(name ...).
type CommandRef struct {
	EffectContext *EffectContext
	ChannelID     string
	CommandName   string
	Argument      string
	EventData     map[string]any
	Authorization CommandExecutionAuthorization
	State         *RefState
}

// StreamerData is the minimal channel owner info exposed to functions.
type StreamerData struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// RandomUserState tracks random-chatter selections within one run.
type RandomUserState struct {
	Selected       map[string]struct{}
	Blacklist      []string
	BlacklistReady bool
	BlacklistErr   error
}

// SimulationCache is the in-memory cache used by test/simulation runs.
type SimulationCache interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	Del(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
}

// Simulation mirrors the opt-in test hook from the TypeScript engine. Never
// set for real command execution.
type Simulation struct {
	Cache           SimulationCache
	ResolveViewerID func(login string) (string, bool)
	// CallFunction returns (value, handled, error). handled=false runs the real
	// registered function.
	CallFunction func(ctx context.Context, name string, args []Value, context *Context) (Value, bool, error)
}

// Context is the mutable per-execution AST context. Evaluation is strictly
// sequential; one Context pointer travels through the whole run.
type Context struct {
	RandomUserState *RandomUserState
	SharedReads     map[string]any // per-run shared read cache
	EffectContext   *EffectContext
	Simulation      *Simulation
	Variables       map[string]any
	Arrays          map[string][]string

	BroadcasterID              string
	UserID                     string
	UserLogin                  string
	UserDisplayName            string
	UserPlan                   Plan
	UserLevel                  int
	EnforceFunctionPermissions bool
	Authorization              *Authorization

	Argument     string
	Count        int
	EventData    map[string]any
	EventsubData map[string]any
	ExtraContext map[string]any
	Streamer     *StreamerData

	Platform     string
	ScopeType    string
	ScopeName    string
	ScopeAliases []string
	CommandName  string
	CommandID    string

	CommandReferences []CommandRef
	CommandRefBudget  *RefBudget
	VisitedCommands   map[string]struct{}
	CommandRefDepth   int

	LoopExit  string
	LoopVars  map[string]string
	LoopDepth int

	CommandResponses     []string
	CommandVariables     map[string]string
	UserCommandVariables map[string]string

	CountModified  bool
	TimerDepth     int
	TimerScheduler TimerScheduler

	SaveResponses func(ctx context.Context) error

	// Internal per-run viewer lookup memoization (not serialized).
	viewerMemo    map[string]viewerMemoEntry
	viewerLookups int
}

type viewerMemoEntry struct {
	id string
	ok bool
}
