# AST engine contract (`dimacron/internal/ast`)

Native Go port of the DomDimaBot command language from `dimabot/src/utils/ast_parser` at bb6f4075
(tokenizer, parser, registry, evaluator, render, effects, timer) plus the engine halves of
`ast_timer_runtime.ts`, `ast_command_delivery.ts`, `special_parser.handler.ts` (context build and
render pipeline), `special_parser.userlevel.ts`, `activity_command.ts` (command rows) and
`permissions/roles.ts` (identity parsing). Strings are Go UTF-8: lengths are runes, comparisons are
bytes, whitespace is Unicode `White_Space` plus U+FEFF. No UTF-16 emulation and no JavaScript.

## Package graph (no cycles)

```
internal/jobs/*  ──► internal/commands ──► internal/ast/functions ──► internal/ast ──► internal/core
        │                    │                                          ▲
        └────────────────────┴──► internal/ast/state ───────────────────┘ (optional import)
```

- `internal/ast` imports only the standard library, `internal/core`, `go-redis/v9` and
  `golang.org/x/text`. It never imports `functions`, `state`, `commands`, `jobs`, `registry` or
  `supervisor`.
- `internal/ast/functions` (function owners) imports `ast` and providers; never `commands`/`jobs`.
- `internal/ast/state` implements `ast.VariableStore`; it may import `ast` for the
  `ast.ErrQuotaBusy` sentinel only. `ast` never imports it.
- `internal/commands` composes: builds the `*ast.Registry`, calls every function group, builds one
  `*ast.Engine`, implements `ast.ReferenceExecutor` (the command handler), `ast.ChatSender` and the
  streamer lookup. Jobs import `commands` and `ast` DTOs only.

## Files in `internal/ast` (this owner)

| File | Contents |
| --- | --- |
| `value.go`, `jsjson.go` | `Value` domain and the exact conversions the language uses (text, numbers, truthiness, JSON arrays) |
| `node.go` | `Node`, `Accessor`, `Segment`, wire-compatible JSON (`{"type":"root","children":[…]}`), `Print` |
| `syntax.go`, `tokenizer.go`, `parser.go` | `Syntax` registry (`$(`, `%(`, `*(`, `^(`, `%del(`, `#(`), `Tokenize`, `Parse` |
| `render.go` | `ScanSourceSegments`, `Engine.Render`, `UnescapeRenderedText` |
| `context.go` | `ExecutionContext`, `Run`, `RefBudget`, `RandomUsers`, plan limits |
| `permissions.go` | `Identity`, `Authorization`, `ExecutionAuthorization`, `ParseIdentity`, `AuthoredUserLevel`, `PermissionDeniedMessage` |
| `registry.go` | `Registry`, `Handler`, `Call`, `Metadata`, `Group` |
| `engine.go`, `evaluate.go`, `loops.go`, `variables.go` | `Engine`, `Evaluate`, loops, variable storage semantics |
| `stores.go` | `VariableStore`, `CacheStore`, `RedisCache`, `MemoryCache`, `ViewerResolver` |
| `reference.go` | `#(cmd)` deferred references, `CommandReferenceRequest`, `ReferenceState` |
| `effects.go` | `Effect` provenance (pet, goal, widget signal keys) |
| `timer.go`, `timerqueue.go` | `$(timer)`, `TimerContext` snapshot, Redis `TimerQueue`, `ExecuteTimerJob` |
| `delivery.go`, `activity.go` | `Delivery.Deliver`, command activity rows |
| `special.go`, `placeholders.go` | `SpecialContext`/`SpecialResult` DTOs, `NewSpecialContext`, `Engine.RenderSpecial`, `&pN`/`&t` |
| `errors.go` | sentinels |

## Core API

```go
eng, err := ast.NewEngine(env, ast.Options{Functions: reg})   // env *core.Env; no I/O here
res := eng.Parse(src)                         // ast.ParseResult{AST *Node, Error string}
r, err := eng.Evaluate(ctx, node, ec)         // ast.Result{Value Value, Context *ExecutionContext}
out, err := eng.Render(ctx, text, ec)         // ast.Rendered{Text string, Context *ExecutionContext}
sr, err := eng.RenderSpecial(ctx, text, sc, ast.SpecialDeps{Streamer: s, Store: st})
```

- `Options`: `Functions *Registry` (required), `Syntax *Syntax` (default `NewSyntax()`),
  `Cache CacheStore` (default `NewRedisCache(env.Redis)`), `Viewers ViewerResolver` (nil: every
  other-viewer selector resolves to "no user"), `Timers TimerScheduler` (default
  `NewTimerQueue(env.Redis, env.Clock)`), `Rand func(n int) int` (default `math/rand/v2`),
  `Log core.Logger` (default `env.Log`). Clients are fetched lazily per call.
- `Evaluate` error means the run aborted: context cancellation, a `CacheStore` failure, a
  `SaveResponses` failure, or a handler error/panic (`*FunctionError`, unwraps to the cause). TS
  rejects in exactly these cases. Everything else is in-band text (`[Unknown function: x]`,
  `[Parse error: …]`, `Error: permission denied - …`, `timer: …`).
- `SpecialDeps{Streamer, Store, SaveResponses, OnSpecial}`: `OnSpecial func(ctx)` (optional,
  for `internal/commands`) runs once per `RenderSpecial` right after `&pN`/`&t` resolved
  successfully and before the context is built; it never runs when placeholders fail
  (`[Parser error: …]`).
- One run is single-goroutine. `Run.AddReference`, `ExecutionContext.SharedRead`, `RandomUsers`
  and `Effect` counters are goroutine-safe.

## Function registration (owners: `internal/ast/functions/*.go`)

```go
type Handler func(call *ast.Call) (ast.Value, error)
type Call struct { Ctx context.Context; Name string; Args []ast.Value; Exec *ast.ExecutionContext; Engine *ast.Engine }
func (r *Registry) Register(name string, h Handler, meta *Metadata) error // overwrites; nil meta keeps old metadata
type Group struct { Name string; Register func(*ast.Registry) error }
```

- Args are already evaluated left to right. Mutate `call.Exec` (count, loop exit, responses) as TS
  mutates `ctx`. Return `ast.Undefined` (nil) for TS `undefined`. Use `ast.Text`, `ast.JSString`,
  `ast.JoinArgs`, `ast.ToNumber` for conversions. Never parse returned text again.
- `Metadata.MinUserLevel` (default 1) is enforced by the engine before the handler runs when
  `ec.SkipFunctionPermissions` is false. Handlers never re-check it.
- Errors abort the render; return `ast.ErrRequiredGoalContribution` (wrapped is fine) for the
  durable goal journal failure. Panics are recovered into `*FunctionError`.
- `timer` is reserved by the engine. `break`/`continue` set `call.Exec.LoopExit`.
- Provider access (Twitch, Mongo, cache) is injected into each group constructor by
  `internal/commands`; a group never reads globals or opens connections at registration.
- Composition order is the TS order in `functions/index.ts`; later registrations win.

| Group file (`internal/ast/functions/`) | TS source | Names |
| --- | --- | --- |
| `overlay.go` | overlay.functions.ts | `overlay.*` |
| `availability.go` | availability.functions.ts | availability (enable/disable, restore) |
| `roulette.go` | roulette.functions.ts | `roulette*` |
| `user.go` | user.functions.ts | `user`, `randomuser`, user info |
| `random.go` | random.functions.ts | `random*` |
| `moderation.go` | moderation.functions.ts + helpers | `ban*`, `timeout*`, `mod*`, `vip*` (restore loop is never started in cron) |
| `twitch.go` | twitch.functions.ts | `poll.*`, `prediction.*`, Twitch reads |
| `count.go` | count.functions.ts | `count`, `scount`, `bits` |
| `channel.go` | channel.functions.ts | `set.title`, `set.game`, channel actions |
| `interaction.go` | interaction.functions.ts | shoutout, raid, interactions |
| `clip.go` | clip.functions.ts | `clip*` |
| `followage.go` | followage.functions.ts | `followage*` |
| `eventsub.go` | eventsub.functions.ts | `event.*` reads |
| `tts.go` | tts.functions.ts | `tts*` |
| `pet.go` | pet.functions.ts | `pet.*` (uses `Effect.NextPetAction`) |
| `widget.go` | widget.functions.ts | `widget.*` (uses `Effect.NextWidgetSignal`) |
| `goals.go` | goals.functions.ts | `goal.*` (uses `Effect.NextGoalContribution`) |
| `trigger.go` | trigger.functions.ts | `trigger*` |
| `delay.go` | delay.functions.ts | `delay`, `break`, `continue` |
| `chat.go` | chat.functions.ts | chat actions |
| `defense.go` | defense.functions.ts | defense actions |
| `pin.go` | pin.functions.ts | `pin*` |
| `string.go` | string.functions.ts | string helpers |
| `all.go` | functions/index.ts | `Groups(deps) []ast.Group` in TS order |

## Variables state (owner: `internal/ast/state`)

```go
type VariableStore interface {          // one value per (channel, global scope, userID, name)
	Load(ctx context.Context, name, userID string) (string, error)          // "" = missing
	Save(ctx context.Context, name, value, userID string) (bool, error)    // value "" = delete
}
```

`userID == ""` is the channel scope. The engine calls `Save(name, "", userID)` for deletes and
keeps its per-run cache only when `Save` returns `(true, nil)`; on Free a `nil` store or a refusal
never caches. Load errors are logged and read as "". The implementation must match
`special_parser.handler.ts` and `ast_variable_quota.ts`:

- Collection `ast_variables`, document key `{channelID, scopeType:"global", scopeName:"global", userId}`,
  values under `variables.<name>`; upsert sets `userLogin` to `"id:<userId>"` (or `""`) on insert;
  duplicate key 11000 retries once without upsert.
- Load: global doc value if the field exists (an empty string is a tombstone), else the newest
  trigger-local doc (`scopeType != "global"`, `scopeName` exists, field exists), sorted
  `updatedAt:-1, _id:-1`.
- Reject names that are empty, contain `.` or NUL, start with `$`, or equal `__proto__`,
  `constructor`, `prototype`.
- Delete (`value ""`): keep a `""` tombstone only if a trigger-local doc still holds the field,
  otherwise `$unset`.
- Paid plans write directly. Free writes run the quota: Redis lease `ast:quota:<channel>:<viewer|channel>`
  (SET NX EX 10, 2 s wait with 10–30 ms jitter, token-checked Lua release), active-name aggregation,
  the limit from `ast_variable_limits.ts`, Mongo `maxTimeMS` 1500, joined in-flight checks per
  (channel, viewer, name). Return `ast.ErrQuotaBusy` (logged, treated as refused) when the lease wait expires.

Cache variables (`#x`, `##x`) need no owner: the engine uses `CacheStore`
(`twitch:<channel>:variable:<name>[:id:<userId>]`, SET EX 86400).

## Execution context (`ExecutionContext`)

Built by `NewExecutionContext()` (TS `createExecutionContext` defaults: platform `twitch`, scope
`command`, plan `free`, level 1, permissions enforced, budget 50) or `NewSpecialContext` (authored
AST: `SkipFunctionPermissions = true`, authorization `authored`). Maps (`Variables`, `Arrays`,
`CommandVariables`, `UserCommandVariables`) and `*Run` are shared by copies, like TS spread copies;
scalars travel through the returned context. `SkipFunctionPermissions` is the inverse of TS
`enforceFunctionPermissions` so the zero value is safe.

## References and delivery

- `#(cmd args)` appends a `CommandReferenceRequest` to `ec.Run` (never text). Limits: depth 5,
  visited set per call path, a shared `*RefBudget` (50). Authored references fork the `Effect`.
- `Delivery{Send ChatSender, Execute ReferenceExecutor, Activity ActivityRecorder, Log, Clock}`.
  `Deliver(ctx, channelID, *DeliveryMessage, chatEnabled)` sends trimmed text first, then runs
  references in order, recursing with `referencePath/<index>`. A failed send stops the chain; a
  reference error is recorded (`trigger:"reference"`) and logged, never returned.
- `ReferenceExecutor` (owner `internal/commands`) receives the request verbatim and returns
  `ReferenceResult{Error, Message, Type, References}`; `Type` uses the TS handler codes
  (`command_not_found`, `command_cooldown`, `command_disabled`, `permission_denied`, …).
- `ActivityRecorder.RecordActivity(ActivityInput)` (owner: domain/activity) must not block;
  `RecordCommandActivity` recovers panics.

## Timers

- `$(timer seconds body…)`: validates (2+ args, depth < 5, Twitch channel, 1…604800 s), evaluates the
  duration without effect authority, schedules the unevaluated body, returns "".
- `TimerQueue` keys and scripts are byte-compatible with the TS bot: `ast:timers:pending`,
  `ast:timers:job:<id>`, `ast:timers:channel:<channel>`, 100 per channel, 10 000 total, 64 KiB
  job, 10 min grace, job JSON version 1 (`TimerJob`, `TimerContext`). Cron only enqueues; the
  bot (or `TimerQueue.Pending`/`Claim` + `ExecuteTimerJob`) runs due jobs at most once.
- `ExecuteTimerJob(ctx, eng, job, base TimerBase, d *Delivery)` rebuilds the context exactly like
  `executeAstTimerJob` (current plan, saved identity, variables, loop values, budget).

## DTOs for worker owners

`SpecialContext` (TS `ISpecialParserContext`), `SpecialResult`, `Message`, `DeliveryMessage`,
`SendResult`, `ChatDelivery`, `CommandReferenceRequest`, `ReferenceResult`, `TimerJob`,
`TimerContext`, `CommandAttempt`, `ActivityInput`, `Streamer`, `Plan`. Typical scheduled worker:

```go
sr, err := eng.RenderSpecial(ctx, msg, ast.SpecialContext{ChannelID: id, ScopeType: "timer", ScopeName: name,
	UserPlan: plan, UserLevel: ast.Level(10), EventData: ev}, ast.SpecialDeps{Streamer: s, Store: store})
res, err := delivery.Deliver(ctx, id, &ast.DeliveryMessage{ParsedText: strings.TrimSpace(sr.ParsedText),
	References: sr.References, Origin: "timer"}, true)
```

## Not ported (outside cron)

`simulate.ts` (docs assistant test runs, API only) and the in-bot `AstTimerScheduler` timer loop
(`setTimeout` arming); the queue primitives it needs are here.
