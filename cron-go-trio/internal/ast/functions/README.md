# Cron function composition

Workers use `commands.New(env *core.Env) (*commands.Client, error)` once per worker. No I/O at construction.
Client exposes `Engine *ast.Engine`, `Delivery *ast.Delivery`, `Activity ast.ActivityRecorder`,
`RenderSpecial(ctx context.Context, text string, sc ast.SpecialContext) (ast.SpecialResult, error)`,
`SpecialDeps(ctx context.Context, channelID string, plan ast.Plan) (ast.SpecialDeps, error)`,
`SendChat(ctx context.Context, channelID, text string, delivery ast.ChatDelivery) (ast.SendResult, error)` for already-rendered plain text,
and `Close(ctx context.Context) error` to drain activity and growth submissions after all calls finish. See [AST.md](../../../AST.md) for delivery and DTOs.

All groups share package functions. Define one function per file stem below, e.g.
`func registerOverlay(r *ast.Registry, d Deps) error`. Use these exact names in this order.

```
registerOverlay registerAvailability registerRoulette registerUser registerRandom
registerModeration registerTwitch registerCount registerChannel registerInteraction
registerClip registerFollowage registerEventsub registerTts registerPet registerWidget
registerGoals registerTrigger registerDelay registerChat registerDefense registerPin registerString
```

all.go owns `Groups(d Deps) []ast.Group`. common.go provides

```go
type GrowthRecorder interface {
    RecordTriggerSent(channel, source string)
    RecordAIRequested(channel, requestID string)
    RecordAIAnswered(channel, requestID string, tokens, credits int64)
}
type Deps struct {
    Env *core.Env
    Twitch *twitch.Client
    Billing *billing.Client
    Chat ast.ChatSender
    Activity ast.ActivityRecorder
    Growth GrowthRecorder
    Rand func(n int) int // [0,n), positive n
}
func register(r *ast.Registry, name string, level int, h ast.Handler) error
func arg(c *ast.Call, i int) ast.Value // zero-based, nil if missing
func textArg(c *ast.Call, i int) string // ast.Text(arg(c,i))
func join(c *ast.Call, start int) string // space-joined remaining arguments
func database(c *ast.Call, d Deps) (*mongo.Database, error)
func cache(c *ast.Call, d Deps) (*redis.Client, error)
```

Use `d.Chat.Send` for rendered text. It records the bot message through the same recorder as delivery. Use `d.Activity.RecordActivity` for separate action rows.

After the trigger API accepts a real send, call `d.Growth.RecordTriggerSent(c.Exec.BroadcasterID, growth.TriggerRunSource(c.Exec.EventData))`.
For AI, call `d.Growth.RecordAIRequested(channel, requestID)` once at the first model call, even if it fails. On a completed answer, use the same ID with `d.Growth.RecordAIAnswered(channel, requestID, tokens, credits)` and the totals across all rounds.
The command client acquires the shared process producer on first use and drains it at shutdown. Handlers never construct or close a producer or launch a goroutine.

Use ast conversions and internal/doc for BSON, UTF-8 limits and IDs. Prefix group-specific helpers with the group name to avoid collisions. No connections or background workers during registration. Never import commands from functions.
