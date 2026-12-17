# AST port contract (dimacron)

Authoritative for `internal/ast` and subpackages. Baseline: commit `bb6f4075` (`dimabot/src/utils/ast_parser/`, `handlers/special_parser.handler.ts`, `utils/ast_command_delivery.ts`, `utils/ast_timer_runtime.ts`) and paths below. Native Go 1.25 only: no Node, JS eval, UTF-16 emulation or stubs. If an action cannot be faithfully ported, stop and record it in `CONTRACT.md`; never invent behavior.

## Worker-reachable paths (traced by imports)

| Worker | Path | AST use |
|---|---|---|
| `timer` | `workers/timer.worker.ts` -> `utils/timer_runtime.ts:renderTimerMessage` -> `handlers/special_parser.handler.ts:parseSpecialCommands` -> `utils/ast_command_delivery.ts:deliverAstMessage` | `ModeExecute`; authored context, `userLevel 10`, synthetic broadcaster chatter, `scopeType=timer`; `deliverAstMessage` sends outer text then refs. AST `$(timer …)` schedules a Redis job for the bot scheduler. |
| `widgets` | `workers/widgets.worker.ts` -> `widgets/service.ts:launchPoll` | Builds `$(start.poll "…")`, calls `parseSpecialCommands` (`ModeRender`), requires empty `parsedText`; no chat delivery. DBD domain-event rules in `widgets/event-model.ts` do not parse AST. |
| `roulette-actions` | `workers/roulette-actions.worker.ts` -> `roulette/actions.ts:executeWinnerAction` | `ModeExecute` with `scopeType=roulette`, owner plan, `literalArguments=true`, actor argument/event data, variables `roulette_id`, `roulette_draw_id`, `roulette_item_id`, `roulette_item`; then delivery. |
| roulette service | `roulette/service.ts:checkSources` (shared by API and worker AST `roulette.*` actions) calls `parse(source).error` | Syntax validation for `add`/`update`/`import` item actions (`ModeParse`); no evaluation. |
| `goals` | `workers/goals.worker.ts` -> `goals/completion.ts:runGoalAction` | `type:"ast"` calls `parseSpecialCommands` (`scopeType=goal`, `scopeName=goalID`, current plan, `userLevel 10`, literal args) then delivery. `type:"message"` bypasses the parser (`ModeDeliverLiteral`). |
| `domain-events` | `workers/domain_events.worker.ts` -> `domain_events/chat_announcement_events.ts` -> `functions/chats/send_message.chat.ts` -> `parseSpecialCommands` then send/refs | Only `chat-announcements-v1` parses AST (`channel.bits/follow/subscription` and supported chat notices). `account-health-notifications-v1` calls `sendMessage` without a context (plain text, no parse). Effect authority is minted only for durable `twitch-eventsub`, scoped `eventsub:<configId>:<originalType>`. |
| `duel` | `duel/completion.ts` | No AST path: `sendTwitchChatMessage` has no parse context; widget feed carries plain data. Do not add AST here. |

Other workers have no AST parse/delivery path; roulette validation is included.

## Package split

- `internal/ast` (`types.go`, `tokenizer.go`, `parser.go`, `registry.go`, `render.go`, `evaluate.go`, `context.go`, `effects.go`, `deliver.go`): grammar, renderer, evaluator, permissions, effect provenance, delivery, engine. No Mongo/Valkey/Twitch clients.
- `internal/ast/state` (`store.go`, `mongo.go`, `redis.go`): AST variable/cache state and viewer-ID lookup; owns legacy fallback, tombstones, free quota and keys.
- `internal/ast/functions` (`register.go`, per-domain adapters): every baseline function, metadata/aliases, arguments, return strings, typed adapters to shared services. No parser/evaluator.

## Public API (single worker entry point)

```go
package ast

type Plan string
const (PlanFree Plan = "free"; PlanPremium Plan = "premium"; PlanPro Plan = "pro")

type Mode uint8
const (
    ModeParse Mode = iota // tokenize/parse only; returns parse error, never evaluates
    ModeRender            // parse + evaluate; no outer chat send
    ModeExecute           // parse + evaluate + deliver outer message and command refs
    ModeDeliverLiteral    // deliver Source literally; no parser, no refs
)

type ContextSpec struct {
    Platform, ChannelID string
    ScopeType, ScopeName string
    ScopeAliases []string
    EventData, EventsubData map[string]any
    Argument string
    Count int
    Variables map[string]string
    UserPlan Plan              // empty: account plan, else free
    UserLevel *int             // nil: resolveAuthoredAstUserLevel
    ExtraContext map[string]any
    EffectContext *EffectContext // verified ingress only
    RefState *RefState
}

type Request struct {
    Mode Mode
    Source string
    Context ContextSpec
    LiteralArguments bool
    Delivery DeliveryOptions
}

type DeliveryOptions struct { ChatEnabled bool; Origin, ReferencePath string; Actor Actor }
type DeliveryResult struct { Attempted, Error bool; Message, Type string; Status, Sent int }
type Result struct {
    ParsedText string
    Count int
    CountModified bool
    CommandReferences []CommandRef
    Delivery DeliveryResult
}

type Engine struct { /* immutable after NewEngine */ }
func NewEngine(env *platform.Env, deps Deps) (*Engine, error)
func (e *Engine) Execute(ctx context.Context, req Request) (Result, error)
```

`Deps` contains `Store state.Store`, `Registry *Registry`, `Delivery DeliveryAdapter`, `Accounts AccountLookup`, `Clock`, `Logger`; `platform.Env` supplies shared clients (`Mongo`, `Cache`, `HTTP`, `Twitch`, `Log`, `Metrics`, `Clock`). `Execute` is the only API workers call: `ModeParse` roulette validation, `ModeRender` widgets, `ModeExecute` timer/roulette-actions/goals/domain-events, `ModeDeliverLiteral` goal messages. `error` is non-nil only for invalid request/cancellation/deadline or fatal adapter failure; parse, permission, function and delivery failures remain in `Result.ParsedText`/`Result.Delivery` as baseline.

## Parser/evaluator contract

- Reproduce `tokenizer.ts`, `registry.ts`, `parser.ts`, `render.ts`, `evaluate.ts`, `types.ts` semantics: start tokens `$(`, `%(`, `*(`, `^(`, `%del(`, `#(`, dotted function names, variables `#` cache, `##` cacheUser, `*` db, `**` dbUser, memory default, array accessors (`array`, `index`, `random`, `length`, `append`, `setIndex`, `remove`, `clear`), templates, literals, arrays, ternary, unary/binary precedence, `for` range/foreach, `break`/`continue`, `commandRef`, root space-joining, render segment scan/escape rules, `unescapeRenderedText`, and placeholder `&pN`/`&t` with literal-argument binding.
- Context construction mirrors `createSpecialExecutionContext`: extract chatter/broadcaster/numeric fields; normalize scope (`trim`, spaces -> `_`, default `default`), aliases deduped; `resolveAuthoredAstUserLevel` (provided finite level max with badge-inferred moderator level 7; no chatter identity => 10); authored authorization (`origin:"authored"`, broadcaster tag at level >=10), `EnforceFunctionPermissions=false`; account plan fallback; seeded memory variables and literal placeholders; variable load/save/delete callbacks via `state.Store`; `Count`/`CountModified`.
- Permission gate matches `evaluate.ts`: minUserLevel check only when `EnforceFunctionPermissions != false`; denied string exactly `buildPermissionDeniedMessage`. Preserve function-specific checks (e.g. `goal.add`, `widget.signal*`, `pet.*`, `ban.self`, overlay controls). Never infer authority from synthetic event badges; effect provenance is only `EffectContext` from verified Twitch ingress.
- UTF-8: source is valid UTF-8; parser/tokenizer scan ASCII delimiters by byte offset and preserve raw UTF-8 bytes. Deliberate string semantics: `length` and `slice` count/index Unicode runes; `upper/lower/title/capitalize` use Unicode-aware mappings; `user ignore` filters use Unicode categories; no surrogate splitting. Document this divergence from JS UTF-16 in tests.

## State storage

```go
package state
type VariableKey struct { Platform, ChannelID, UserID, Name string }
type Store interface {
    CacheGet(ctx context.Context, key string) (string, bool, error)
    CacheSet(ctx context.Context, key, value string, ttl time.Duration) error
    CacheDel(ctx context.Context, key string) error
    CacheExists(ctx context.Context, key string) (bool, error)
    LoadVariable(ctx context.Context, k VariableKey) (string, bool, error)
    SaveVariable(ctx context.Context, k VariableKey, value string, plan Plan) (bool, error)
    DeleteVariable(ctx context.Context, k VariableKey, plan Plan) (bool, error)
    ResolveViewerID(ctx context.Context, login string) (string, bool, error)
}
func CacheKey(platform, channelID, name, userID string) string
```

Preserve cache key `platform:broadcasterId:variable:name` plus `:id:userId` and TTL 86400; Mongo `ast_variables` with `channelID`, `scopeType:"global"`, `scopeName:"global"`, `userId`, `variables.<name>`, legacy newest-trigger fallback, empty-string tombstone, rejected names (`.`, NUL, `$` prefix, proto names), free-plan quota (`saveFreeVariable`), duplicate-key retry by ID. `ResolveViewerID` mirrors Helix lookup (2.5 s timeout, login/ID validation); evaluator memoizes per run, cap 25. Methods are context-aware and concurrency-safe.

## Functions/action adapters

```go
package functions
type Adapters struct { /* narrow typed interfaces per shared service */ }
func RegisterAll(r *ast.Registry, deps Adapters) error
```

`Registry` is immutable after registration and exposes `Lookup(name) (Handler, FunctionMeta, bool)`. `Handler` is `func(context.Context, *Call, []Value) (Value, error)`; `Call` carries `*Context` and `state.Store`. `Adapters` wraps shared clients/services for chat; channel/Helix; moderation; users; interactions; clips; eventsub; TTS; pets; widgets; goals; triggers; flow; overlay/availability; defense; pins; strings; roulette; timers. Port every function in `functions/index.ts` with exact names, aliases, metadata, arguments and return strings; add none. `timer` is lazy, requires platform `twitch`, `1..604800` seconds, depth `<5`; scheduling writes the existing `version:1` `AstTimerJob` JSON shape, 64 KiB limit, 100/channel and 10000 pending limits to `ast:timers:pending`, `ast:timers:job:<id>`, `ast:timers:channel:<channelID>` for the bot scheduler.

Delivery mirrors `deliverAstMessage`: trim outer text; if chat enabled/nonempty send first; on send error return immediately without refs; then drain refs once in authored order, execute via `CommandExecutor` (`commands.handler.ts` semantics: lookup, enabled, authorization, cooldown, count update, recursive authored parse), record activity outcomes, recursively deliver successful ref results with `origin:"command"`, actor from request, path `<parent>/<index>`; return `DeliveryResult` with `sent` count. Empty outer text still dispatches refs. Ref budget 50, depth 5, visited key `broadcasterId:lower(name)`, authorization authored => broadcaster identity; LLM fallback preserves `resolveCommandRefAuthorization`.

`EffectContext` is opaque, non-serializable, and minted only by `NewTwitchEffectContext` with baseline validation; `ScopeEffect` appends config ID; `ForkEffect` appends `reference:N` only when scoped; per-run signal budget 5; keys exactly `pet:v1:<sha256([path,next++])>`, `goal:v1:…`, `signal:v1:<sha256([origin.id,path,signalNext++])>`. Timer snapshots omit effect authority and increment `timerDepth`. Never serialize it into JSON.

## Concurrency and failures

`Engine` is immutable; concurrent `Execute` calls are safe. Every call gets fresh runtime maps; no package-level mutable state or cross-run caches. Within a run, evaluation is strictly sequential left-to-right (root children, args, template segments, array items, loop body), preserving side-effect order. `delay` waits only its context; no unbounded goroutines. Actions run synchronously through adapters; per-run `sharedReads` deduplicates reads. `Store`/adapters are concurrency-safe. Parse errors render `[Parse error: …]`; unclosed segments stop with `[Parse error: Unclosed expression]`; unknown functions render `[Unknown function: name]`; action failures return baseline strings, never panic. Delivery/reference errors are recorded in `Result.Delivery`.

## Acceptance examples (must pass)

1. Timer: `Hello $(upper hola) $(user)!` with synthetic timer chatter => `Hello HOLA streamer!`; `%(x)` reads seeded memory; `ModeExecute` sends outer text then executes `#(other)` once in order.
2. Widgets: `$(start.poll "Card;Card 1/Card 2/Card 3/Card 4/Card 5;30;0")` in `ModeRender` returns empty `ParsedText`, invokes one `start.poll` action, sends no chat; shared parser is used by all five consumers.
3. Roulette: `ModeParse` accepts `$(roulette.add wheel "Prize" 2 10)`, rejects unclosed `$(`; no action runs.
4. Goals: `type:"ast"`, `scopeType=goal`, source `Done $(upper ok)` => `Done OK`; `type:"message"` with `$(upper ok)` delivers literal `$(upper ok)`.
5. Domain events: durable `twitch-eventsub` chat announcement with scoped effect context runs `$(widget.signal hype)` once with stable `signal:v1:…` key; timer context with same source returns `Error: widget_signal_context_required`; `goal.add` without provenance returns `Error: goal_permission_required`.
6. UTF-8: `$(length "ñ😀")` => `2`, `$(slice 1 "ñ😀")` => `😀`, `$(upper "ñandú")` is valid UTF-8; parser preserves multibyte literals byte-for-byte.
7. Timer AST: `$(timer 5 hi $(upper ok))` schedules the unevaluated root body with `timerDepth+1`, no `effectContext`; depth 5 returns `timer: maximum nested timer depth reached`; seconds 0/604801 return range error.
