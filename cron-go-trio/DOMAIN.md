# Domain consumer contract

The engine owns all files in internal/domain and internal/jobs/domainevents except wiring*.go. The job exports Run(ctx context.Context, env *core.Env) error. The parent starts it with --worker=domain-events. Its children reexec the same binary with --worker=domain-events --consumer=<id> and IPC on fd 3. Forward these args in core.Env.Args. Each process owns its own Env.

Each handler owner writes their independent package and one wiring file in internal/jobs/domainevents, package domainevents. Wiring files import handlers. Handlers import dimacron/internal/domain and dimacron/internal/core, never jobs. If the orchestrator assigned another feature package name, use that package and keep the same binding. Example for wiring_goals.go

```go
package domainevents

import "dimacron/internal/goals"

func init() {
    Bind("channel-goals-v1", goals.Channel)
    Bind("goal-custom-contributions-v1", goals.Custom)
}
```

Bind(id string, handler domain.Handler) rejects unknown, duplicate or nil handlers. All fifteen must be bound before Run. No connections in init. Each function has the following exact signature and receives a validated event by value.

```go
// dimacron/internal/domain
type Handler func(ctx context.Context, env *core.Env, event Event) error
type Event struct {
    ID bson.ObjectID
    EventKey, Source, SourceEventID, Type, Topic string
    SchemaVersion int
    OwnerUserID, ChannelID, StreamID string
    Subject bson.M
    OccurredAt, JournaledAt, ExpiresAt time.Time
    Payload, Metadata bson.M
}
func Missing(prerequisite string) error
func Validate(event Event) error
```

Fields have matching Mongo BSON tags. Nested documents are bson.M, arrays bson.A, numbers native BSON numeric types. Use the v2 driver. Missing optional strings are empty. Return nil for successful processing, domain.Missing("metric-session:"+key) or another exact TypeScript prerequisite string for delayed recovery, and a non-nil error for required effect failures. Preserve wrapping with %w. The engine owns attempts, leases, deadlines and generic outcomes. Handlers own business receipts, ordering checks and side effects.

| Owner and wiring suffix | Suggested internal package | IDs and exported functions |
| --- | --- | --- |
| raids | raids | raid-history-v1 → History |
| analytics | analytics | stream-timeline-v1 → Timeline, stream-analytics-v1 → Analytics |
| goals | goals | channel-goals-v1 → Channel, goal-custom-contributions-v1 → Custom |
| widgets | widgets | widget-actions-v1 → Actions |
| overlays | overlays | overlay-interactions-v1 → Interactions |
| defense | defense | follow-defense-v1 → Defense |
| operations | operations | stream-operations-v1 → Operations |
| chat | announcements | chat-announcements-v1 → Chat, account-health-notifications-v1 → Health |
| polar | polar | polar-plan-v1 → Plan, polar-credits-v1 → Credits, polar-rewards-v1 → Rewards |
| gifts | gifts | polar-gifts-v1 → Gifts |

Split wiring suffixes further when different agents own functions. Only the handler owner binds each ID.
