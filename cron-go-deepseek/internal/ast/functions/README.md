# `internal/ast/functions` ownership and registration contract

This package ports every baseline AST function from
`dimabot/src/utils/ast_parser/functions/` into native Go. It must not contain a
parser or evaluator; those live in `internal/ast`.

## Shared types

```go
package functions

// Adapters carries the narrow dependencies available to every function group.
// The current contract exposes the worker platform environment directly.
type Adapters struct {
    Env *platform.Env
}
```

All handlers have the `ast.Handler` shape:

```go
func(context.Context, *ast.Call, []ast.Value) (ast.Value, error)
```

where `ast.Value` is `any`, and `ast.Call` carries:

```go
type Call struct {
    Env     *platform.Env
    Context *ast.Context
    Store   state.Store
}
```

The parent AST owner owns `ast.Registry`, `ast.Handler`, `ast.FunctionMeta`,
`ast.Value`, `ast.Context` and `state.Store`. This package only calls
`Registry.Register(name string, handler Handler, meta FunctionMeta) error`.
Every baseline name, alias, metadata field, syntax, example, category,
keyword, surface, permission level and plan/destructive flag must be preserved.
Handlers return the exact baseline user-visible strings; adapter/action
failures return baseline strings rather than panicking.

## Group registration contract

`register.go` exposes:

```go
func RegisterAll(r *ast.Registry, deps Adapters) error
```

`RegisterAll` calls each group once and stops on the first registration error.
Every group function has the same signature:

```go
func registerGROUP(r *ast.Registry, deps Adapters) error
```

The remaining function groups are implemented by their own owners and must
export these exact unexported functions in package `functions`:

| Group | Function | Files / baseline functions |
| --- | --- | --- |
| Twitch | `registerTwitch(r *ast.Registry, deps Adapters) error` | `channel`, `twitch`, `interaction`, `clip`, `followage` functions |
| Moderation | `registerModeration(r *ast.Registry, deps Adapters) error` | `moderation`, `defense`, `pin` functions |
| Community | `registerCommunity(r *ast.Registry, deps Adapters) error` | `goals`, `pet`, `widget`, `roulette` functions |
| Chat | `registerChat(r *ast.Registry, deps Adapters) error` | `chat`, `trigger`, `eventsub`, `tts` functions |
| Overlay | `registerOverlay(r *ast.Registry, deps Adapters) error` | `overlay`, `availability` functions |

Group implementations may split registration across appropriately named
files inside their domain, but must provide the group function above and must
not redefine the shared helpers owned by `common.go`. Group files register
only their own baseline function names; duplicates are returned as errors by
`Registry.Register`.

## Common helpers

`common.go` owns reusable argument/coercion helpers shared by all groups:
`ValueString` (baseline `String(arg ?? '')` semantics for values produced by
the evaluator), `JoinArgs`, `Truthy`, `IsNumericArg`, `ParseIntPrefix`,
`ResolveSliceIndex`, `SanitizeAstInput`, and context/argument accessors. String
handling is native UTF-8: rune-aware operations use Go runes, never UTF-16
code units, and multibyte tests cover the deliberate rune-vs-code-unit
differences.

## Timer wiring contract

`functions/timer.go` registers the baseline lazy `timer` metadata/placeholder
handler; `delay.go` owns the surrounding flow registration. The AST evaluator
special-cases the `timer` name before evaluating arguments and calls its lazy
timer path (`internal/ast/timer.go`), which owns `$(timer …)` constraints,
`TimerContext` snapshot data, the isolated `AstTimerJob` JSON shape, and
Valkey enqueue (`ast:timers:pending`, `ast:timers:job:<id>`,
`ast:timers:channel:<channelID>`, exact baseline Lua and limits). That path
evaluates only the duration argument (without effect authority), snapshots the
context with `timerDepth+1` and without effect authority, wraps remaining
unevaluated arguments in a root body, enqueues, and returns `""` or the
baseline `timer:` error strings. Effects are never serialized and are restored
as nil/omitted on recovery. `functions/timer_test.go` exercises the lazy path
end to end with an offline `TimerScheduler` and fake cache client.
