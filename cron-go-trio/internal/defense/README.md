# Follow defense

Import `dimacron/internal/defense`. Call with the process environment and the operation context.

```go
func ShouldSuppressFollowAlerts(ctx context.Context, env *core.Env, channelID string, eventID ...string) (bool, error)
func SuppressFollowAnnouncement(ctx context.Context, env *core.Env, channelID, eventID string) (bool, error)
func ActionID(channelID, eventID string, kind ...string) string
func EnqueueFollowDefenseBan(ctx context.Context, env *core.Env, follow bson.M, reason string, authorizedAt ...int64) error
func CancelFollowDefenseActions(ctx context.Context, env *core.Env, channelID string) error
func Defense(ctx context.Context, env *core.Env, event domain.Event) error
```

Pass a stable event ID for chat announcements. Propagate storage errors to retry the event. Without an ID the check is read-only and fails open. Each counted suppression leaves a 48-hour receipt. The summary worker subtracts only its claimed count on success.

ActionID defaults to ban. Follow fields use TypeScript names, followedAt is RFC3339 and optional authorizedAt is Unix milliseconds. The raids package owns raid membership, raid ban enqueue and shared state projection. The action worker checks both channel and raid fences before execution.
